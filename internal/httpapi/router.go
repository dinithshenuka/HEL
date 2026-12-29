package httpapi

import (
	"encoding/json"
	"errors"
	"io"
	"log/slog"
	"net"
	"net/http"
	"strconv"
	"strings"

	"github.com/d15labs/hel/internal/a2a"
	"github.com/d15labs/hel/internal/mcp"
	"github.com/d15labs/hel/internal/queue"
	"github.com/d15labs/hel/internal/tasks"
	"github.com/go-chi/chi/v5"
	"github.com/go-chi/chi/v5/middleware"
)

type Config struct {
	BaseURL   string
	Tokens    map[string]tasks.Actor
	DemoToken string
}

func New(service *tasks.Service, cfg Config) http.Handler {
	r := chi.NewRouter()
	r.Use(middleware.RequestID, middleware.Recoverer, http.NewCrossOriginProtection().Handler)
	r.Use(func(next http.Handler) http.Handler {
		return http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
			w.Header().Set("X-Content-Type-Options", "nosniff")
			w.Header().Set("Cache-Control", "no-store")
			r.Body = http.MaxBytesReader(w, r.Body, 1<<20)
			if cfg.DemoToken != "" {
				host, _, _ := net.SplitHostPort(r.Host)
				if host != "localhost" && !net.ParseIP(host).IsLoopback() {
					http.Error(w, "loopback only", 403)
					return
				}
			}
			next.ServeHTTP(w, r)
		})
	})
	r.Get("/healthz", func(w http.ResponseWriter, r *http.Request) { writeJSON(w, 200, map[string]string{"status": "ok"}) })
	if cfg.DemoToken != "" {
		r.Get("/demo.json", func(w http.ResponseWriter, r *http.Request) {
			writeJSON(w, 200, map[string]string{"token": cfg.DemoToken})
		})
	}
	card, rpc := a2a.New(service, cfg.BaseURL)
	r.Method("GET", "/.well-known/agent-card.json", card)
	r.Group(func(r chi.Router) {
		r.Use(cfg.authenticate)
		r.With(agentOnly).Handle("/mcp", mcp.New(service))
		r.With(agentOnly).Handle("/a2a", rpc)
		r.Get("/v1/me", func(w http.ResponseWriter, r *http.Request) { writeJSON(w, 200, tasks.ActorFrom(r.Context())) })
		r.Get("/v1/tasks", func(w http.ResponseWriter, r *http.Request) {
			ctx := r.Context()
			filter := tasks.Filter{Limit: 50}
			query := r.URL.Query()
			for name, dest := range map[string]*int{"limit": &filter.Limit, "offset": &filter.Offset} {
				if query.Has(name) {
					n, err := strconv.Atoi(query.Get(name))
					if err != nil {
						writeError(w, 400, "invalid "+name)
						return
					}
					*dest = n
				}
			}
			page, err := service.List(ctx, tasks.ActorFrom(ctx), filter)
			respond(w, 200, page, err)
		})
		r.Post("/v1/tasks", func(w http.ResponseWriter, r *http.Request) {
			var in tasks.CreateInput
			if !decode(w, r, &in) {
				return
			}
			ctx := r.Context()
			t, err := service.Create(ctx, tasks.ActorFrom(ctx), in, r.Header.Get("Idempotency-Key"))
			respond(w, 201, t, err)
		})
		r.Get("/v1/tasks/{id}", func(w http.ResponseWriter, r *http.Request) {
			ctx := r.Context()
			t, err := service.Get(ctx, tasks.ActorFrom(ctx), chi.URLParam(r, "id"))
			respond(w, 200, t, err)
		})
		r.Post("/v1/tasks/{id}/{action}", func(w http.ResponseWriter, r *http.Request) {
			var in tasks.ActionInput
			if r.ContentLength != 0 && !decode(w, r, &in) {
				return
			}
			ctx := r.Context()
			t, err := service.Act(ctx, tasks.ActorFrom(ctx), chi.URLParam(r, "id"), chi.URLParam(r, "action"), in)
			respond(w, 200, t, err)
		})
	})
	r.Mount("/", queue.Handler())
	return r
}

func (cfg Config) authenticate(next http.Handler) http.Handler {
	return http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		scheme, token, _ := strings.Cut(r.Header.Get("Authorization"), " ")
		actor, ok := cfg.Tokens[token]
		if !ok || !strings.EqualFold(scheme, "Bearer") {
			w.Header().Set("WWW-Authenticate", `Bearer realm="hel"`)
			writeError(w, 401, "valid bearer token required")
			return
		}
		next.ServeHTTP(w, r.WithContext(tasks.WithActor(r.Context(), actor)))
	})
}

func agentOnly(next http.Handler) http.Handler {
	return http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		if tasks.ActorFrom(r.Context()).Role != "agent" {
			writeError(w, 403, "agent token required")
			return
		}
		next.ServeHTTP(w, r)
	})
}

func decode[T any](w http.ResponseWriter, r *http.Request, dest *T) bool {
	dec := json.NewDecoder(r.Body)
	dec.UseNumber()
	dec.DisallowUnknownFields()
	err := dec.Decode(&dest)
	if err == nil && dest != nil {
		err = dec.Decode(new(any))
		if err == io.EOF {
			return true
		}
	}
	var tooLarge *http.MaxBytesError
	if errors.As(err, &tooLarge) {
		writeError(w, 413, "request exceeds 1 MiB")
	} else {
		writeError(w, 400, "expected one JSON object with recognized fields")
	}
	return false
}

func respond(w http.ResponseWriter, status int, data any, err error) {
	switch {
	case err == nil:
		writeJSON(w, status, data)
	case errors.Is(err, tasks.ErrInvalid):
		writeError(w, 400, err.Error())
	case errors.Is(err, tasks.ErrForbidden):
		writeError(w, 403, err.Error())
	case errors.Is(err, tasks.ErrNotFound):
		writeError(w, 404, err.Error())
	case errors.Is(err, tasks.ErrConflict):
		writeError(w, 409, err.Error())
	default:
		slog.Error("task operation failed", "error", err)
		writeError(w, 500, "task service unavailable")
	}
}

func writeError(w http.ResponseWriter, status int, message string) {
	writeJSON(w, status, map[string]string{"error": message})
}

func writeJSON(w http.ResponseWriter, status int, data any) {
	w.Header().Set("Content-Type", "application/json")
	w.WriteHeader(status)
	if err := json.NewEncoder(w).Encode(data); err != nil {
		slog.Warn("write response", "error", err)
	}
}
