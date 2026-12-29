package httpapi

import (
	"context"
	"crypto/rand"
	"log/slog"
	"net/http"
	"strings"
	"sync"
	"time"

	"github.com/d15labs/hel/internal/tasks"
	"golang.org/x/time/rate"
)

const sessionLife = 30 * time.Minute

type SessionStore interface {
	SaveSession(ctx context.Context, id string, actor tasks.Actor, until time.Time) error
	GetSession(ctx context.Context, id string, now time.Time) (tasks.Actor, bool, error)
	DeleteSession(ctx context.Context, id string) error
	ClearSessions(ctx context.Context) error
}

type session struct {
	actor tasks.Actor
	until time.Time
}

type access struct {
	mu       sync.Mutex
	cfg      Config
	sessions map[string]session
	limits   map[tasks.Actor]*rate.Limiter
}

func newAccess(cfg Config) *access {
	return &access{cfg: cfg, sessions: make(map[string]session), limits: make(map[tasks.Actor]*rate.Limiter)}
}

func (a *access) reload(tokens map[string]tasks.Actor, expires map[string]time.Time) {
	a.mu.Lock()
	a.cfg.Tokens = tokens
	a.cfg.Expires = expires
	clear(a.sessions)
	active := make(map[tasks.Actor]struct{}, len(tokens))
	for _, actor := range tokens {
		active[actor] = struct{}{}
	}
	for actor := range a.limits {
		if _, ok := active[actor]; !ok {
			delete(a.limits, actor)
		}
	}
	store := a.cfg.Sessions
	a.mu.Unlock()
	if store != nil {
		ctx, cancel := context.WithTimeout(context.Background(), 5*time.Second)
		defer cancel()
		if err := store.ClearSessions(ctx); err != nil {
			slog.Error("clear sessions on reload", "error", err)
		}
	}
}

func (a *access) cookie(value string, age int) *http.Cookie {
	secure := strings.HasPrefix(a.cfg.BaseURL, "https://")
	name := "hel_session"
	if secure {
		name = "__Host-hel_session"
	}
	return &http.Cookie{Name: name, Value: value, Path: "/", HttpOnly: true, Secure: secure, SameSite: http.SameSiteStrictMode, MaxAge: age}
}

func (a *access) authorize(r *http.Request) (tasks.Actor, int) {
	now := time.Now()
	var actor tasks.Actor
	if r.Header.Get("Authorization") == "" {
		if r.Header.Get("X-HEL-Queue") != "1" || !strings.HasPrefix(r.URL.Path, "/v1/") {
			return tasks.Actor{}, 401
		}
		cookie, err := r.Cookie(a.cookie("", 0).Name)
		if err != nil {
			return tasks.Actor{}, 401
		}
		if a.cfg.Sessions != nil {
			found, ok, err := a.cfg.Sessions.GetSession(r.Context(), cookie.Value, now)
			if err != nil {
				slog.Error("read session", "error", err)
				return tasks.Actor{}, 503
			}
			if !ok {
				return tasks.Actor{}, 401
			}
			actor = found
		} else {
			a.mu.Lock()
			s, ok := a.sessions[cookie.Value]
			if !ok || !now.Before(s.until) {
				delete(a.sessions, cookie.Value)
				a.mu.Unlock()
				return tasks.Actor{}, 401
			}
			actor = s.actor
			a.mu.Unlock()
		}
		// Another tab may have signed into a different account.
		if r.Method != "GET" && r.Header.Get("X-HEL-Actor") != actor.ID {
			return tasks.Actor{}, 401
		}
		a.mu.Lock()
		defer a.mu.Unlock()
	} else {
		a.mu.Lock()
		defer a.mu.Unlock()
		scheme, token, _ := strings.Cut(r.Header.Get("Authorization"), " ")
		var ok bool
		actor, ok = a.cfg.Tokens[token]
		if !ok || !strings.EqualFold(scheme, "Bearer") {
			return tasks.Actor{}, 401
		}
	}
	if expiry, ok := a.cfg.Expires[actor.ID]; ok && !now.Before(expiry) {
		return tasks.Actor{}, 401
	}
	limiter := a.limits[actor]
	if limiter == nil {
		limiter = rate.NewLimiter(5, 30)
		a.limits[actor] = limiter
	}
	if !limiter.Allow() {
		return tasks.Actor{}, 429
	}
	return actor, 200
}

func (a *access) authenticate(next http.Handler) http.Handler {
	return http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		actor, status := a.authorize(r)
		switch status {
		case 401:
			w.Header().Set("WWW-Authenticate", `Bearer realm="hel"`)
			writeError(w, 401, "valid bearer token required")
			return
		case 429:
			w.Header().Set("Retry-After", "1")
			writeError(w, 429, "request limit exceeded")
			return
		case 503:
			writeError(w, 503, "session store unavailable")
			return
		}
		next.ServeHTTP(w, r.WithContext(tasks.WithActor(r.Context(), actor)))
	})
}

func (a *access) login(w http.ResponseWriter, r *http.Request) {
	actor := tasks.ActorFrom(r.Context())
	bearer := r.Header.Get("Authorization") != ""
	if actor.Role != "human" || !bearer || r.Header.Get("X-HEL-Queue") != "1" {
		writeError(w, 403, "human bearer token required")
		return
	}
	id := rand.Text()
	until := time.Now().Add(sessionLife)
	if a.cfg.Sessions != nil {
		if err := a.cfg.Sessions.SaveSession(r.Context(), id, actor, until); err != nil {
			slog.Error("save session", "error", err)
			writeError(w, 503, "session store unavailable")
			return
		}
	} else {
		a.mu.Lock()
		for key, s := range a.sessions {
			if s.actor == actor || !time.Now().Before(s.until) {
				delete(a.sessions, key)
			}
		}
		a.sessions[id] = session{actor, until}
		a.mu.Unlock()
	}
	http.SetCookie(w, a.cookie(id, int(sessionLife.Seconds())))
	writeJSON(w, 200, actor)
}

func (a *access) logout(w http.ResponseWriter, r *http.Request) {
	if r.Header.Get("X-HEL-Queue") != "1" {
		writeError(w, 403, "queue header required")
		return
	}
	expired := a.cookie("", -1)
	if c, err := r.Cookie(expired.Name); err == nil {
		if a.cfg.Sessions != nil {
			if err := a.cfg.Sessions.DeleteSession(r.Context(), c.Value); err != nil {
				slog.Error("delete session", "error", err)
			}
		} else {
			a.mu.Lock()
			delete(a.sessions, c.Value)
			a.mu.Unlock()
		}
	}
	http.SetCookie(w, expired)
	writeJSON(w, 200, map[string]bool{"signed_out": true})
}
