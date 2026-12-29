package main

import (
	"context"
	"encoding/json"
	"errors"
	"flag"
	"fmt"
	"log/slog"
	"net"
	"net/http"
	"net/url"
	"os"
	"os/signal"
	"regexp"
	"strings"
	"sync"
	"syscall"
	"time"

	"github.com/d15labs/hel/internal/httpapi"
	"github.com/d15labs/hel/internal/jobs"
	"github.com/d15labs/hel/internal/postgres"
	"github.com/d15labs/hel/internal/tasks"
)

func main() {
	addr := flag.String("addr", "127.0.0.1:8080", "HTTP listen address")
	demo := flag.Bool("demo", false, "run an isolated loopback demo with sample tasks")
	flag.Parse()
	ctx, stop := signal.NotifyContext(context.Background(), os.Interrupt, syscall.SIGTERM)
	defer stop()
	if err := run(ctx, *addr, *demo); err != nil {
		slog.Error("HEL stopped", "error", err)
		os.Exit(1)
	}
}

func run(parent context.Context, addr string, demo bool) error {
	host, _, err := net.SplitHostPort(addr)
	if err != nil {
		return err
	}
	cfg := httpapi.Config{BaseURL: "http://" + addr}
	var service *tasks.Service
	var db *postgres.Store
	var webhook *jobs.Webhook
	cert, key := os.Getenv("HEL_TLS_CERT"), os.Getenv("HEL_TLS_KEY")
	file := os.Getenv("HEL_TOKENS_FILE")
	if demo {
		cert, key, file = "", "", ""
	}
	if demo {
		if !isLoopbackHost(host) {
			return errors.New("demo must bind to a loopback IP")
		}
		human := tasks.Actor{ID: "alex.morgan", Role: "human"}
		cfg.DemoToken = "demo-human"
		cfg.Tokens = map[string]tasks.Actor{
			cfg.DemoToken: human,
			"demo-agent":  {ID: "ledger", Role: "agent"},
			"demo-admin":  {ID: "admin", Role: "admin"},
		}
		service, err = tasks.Demo(parent, human)
		if err != nil {
			return err
		}
	} else {
		cfg.Tokens, cfg.Expires, err = loadCredentials(file)
		if err != nil {
			return err
		}
		if base := os.Getenv("HEL_BASE_URL"); base != "" {
			u, err := url.Parse(base)
			if err != nil || u.Hostname() == "" || (u.Scheme != "https" && u.Scheme != "http") || u.User != nil || u.RawQuery != "" || u.Fragment != "" {
				return errors.New("HEL_BASE_URL must be an absolute HTTP(S) base URL")
			}
			cfg.BaseURL = strings.TrimRight(base, "/")
		} else if host == "" || net.ParseIP(host).IsUnspecified() {
			return errors.New("set HEL_BASE_URL for A2A discovery when listening on all interfaces")
		}
		if err := validateTransport(&cfg, host, cert, key, os.Getenv("HEL_LOCAL_CONTAINER") == "1"); err != nil {
			return err
		}
		endpoint, secret := os.Getenv("HEL_WEBHOOK_URL"), os.Getenv("HEL_WEBHOOK_SECRET")
		if endpoint != "" || secret != "" {
			webhook, err = jobs.NewWebhook(endpoint, secret)
			if err != nil {
				return err
			}
		}
		dsn := os.Getenv("DATABASE_URL")
		if dsn == "" {
			return errors.New("set DATABASE_URL or run with -demo")
		}
		db, err = postgres.Open(parent, dsn, endpoint)
		if err != nil {
			return fmt.Errorf("open PostgreSQL: %w", err)
		}
		defer db.Close()
		cfg.Sessions = db
		cfg.Ready = db.Ping
		service = tasks.New(db)
	}

	ctx, cancel := context.WithCancel(parent)
	routes := httpapi.New(service, cfg)
	server := &http.Server{
		Addr: addr, Handler: routes,
		ReadHeaderTimeout: 5 * time.Second, ReadTimeout: 15 * time.Second,
		WriteTimeout: 45 * time.Second, IdleTimeout: 90 * time.Second,
		BaseContext: func(net.Listener) context.Context { return ctx },
	}
	var workers sync.WaitGroup
	if file != "" {
		reload := make(chan os.Signal, 1)
		signal.Notify(reload, syscall.SIGHUP)
		defer signal.Stop(reload)
		workers.Go(func() {
			for {
				select {
				case <-ctx.Done():
					return
				case <-reload:
					tokens, expires, err := loadCredentials(file)
					if err != nil {
						slog.Error("credential reload failed", "error", err)
						continue
					}
					routes.Reload(tokens, expires)
					slog.Info("credentials reloaded, browser sessions invalidated")
				}
			}
		})
	}
	workers.Go(func() { sweep(ctx, service) })
	if db != nil {
		workers.Go(func() {
			tick := time.NewTicker(time.Hour)
			defer tick.Stop()
			for {
				if err := db.PurgeDeliveries(ctx); err != nil && ctx.Err() == nil {
					slog.Error("purge deliveries", "error", err)
				}
				select {
				case <-ctx.Done():
					return
				case <-tick.C:
				}
			}
		})
	}
	if webhook != nil {
		workers.Go(func() { webhook.Run(ctx, db) })
	}
	defer func() { cancel(); workers.Wait() }()
	done := make(chan error, 1)
	go func() {
		if cert != "" {
			done <- server.ListenAndServeTLS(cert, key)
			return
		}
		done <- server.ListenAndServe()
	}()
	slog.Info("HEL listening", "url", cfg.BaseURL, "demo", demo)
	select {
	case err := <-done:
		return err
	case <-ctx.Done():
		shutdown, stop := context.WithTimeout(context.Background(), 10*time.Second)
		defer stop()
		return server.Shutdown(shutdown)
	}
}

func sweep(ctx context.Context, s *tasks.Service) {
	tick := time.NewTicker(5 * time.Second)
	defer tick.Stop()
	for {
		if err := s.ExpireDue(ctx); err != nil && ctx.Err() == nil {
			slog.Error("expire tasks", "error", err)
		}
		select {
		case <-ctx.Done():
			return
		case <-tick.C:
		}
	}
}

func credentials(raw string) (map[string]tasks.Actor, error) {
	var groups map[string]map[string]string
	if json.Unmarshal([]byte(raw), &groups) != nil || len(groups["agent"]) == 0 || len(groups["human"]) == 0 {
		return nil, errors.New("HEL_TOKENS must define agent and human ID-to-token maps (see README), or use -demo")
	}
	for role := range groups {
		if role != "agent" && role != "human" && role != "admin" {
			return nil, errors.New("HEL_TOKENS roles must be agent, human, or admin")
		}
	}
	validID := regexp.MustCompile(`^[a-zA-Z0-9][a-zA-Z0-9_.-]{0,63}$`)
	validToken := regexp.MustCompile(`^[A-Za-z0-9._~+/-]{32,}={0,2}$`)
	tokens := map[string]tasks.Actor{}
	ids := map[string]struct{}{}
	for role, accounts := range groups {
		for id, token := range accounts {
			if !validID.MatchString(id) || id == "system" || !validToken.MatchString(token) {
				return nil, errors.New("invalid actor ID or token in HEL_TOKENS (minimum 32 token characters)")
			}
			if _, exists := tokens[token]; exists {
				return nil, errors.New("each actor must have a unique ID and token")
			}
			if _, exists := ids[id]; exists {
				return nil, errors.New("each actor must have a unique ID and token")
			}
			ids[id] = struct{}{}
			tokens[token] = tasks.Actor{ID: id, Role: role}
		}
	}
	return tokens, nil
}

func isLoopbackHost(host string) bool {
	return host == "localhost" || net.ParseIP(host).IsLoopback()
}

func validateTransport(cfg *httpapi.Config, host, cert, key string, container bool) error {
	u, err := url.Parse(cfg.BaseURL)
	if err != nil || u.Path != "" {
		return errors.New("HEL_BASE_URL must be an origin")
	}
	loop := isLoopbackHost(host)
	local := isLoopbackHost(u.Hostname())
	if cert != "" || key != "" {
		if cert == "" || key == "" || u.Scheme != "https" {
			return errors.New("TLS requires HEL_TLS_CERT, HEL_TLS_KEY and an HTTPS HEL_BASE_URL")
		}
		return nil
	}
	if loop && u.Scheme == "https" {
		return nil
	} // TLS terminates at a local proxy.
	if (loop || container) && local && u.Scheme == "http" {
		cfg.LocalOnly = true
		return nil
	}
	return errors.New("external listeners require TLS, or bind to loopback behind an HTTPS proxy")
}

func loadCredentials(file string) (map[string]tasks.Actor, map[string]time.Time, error) {
	if file == "" {
		tokens, err := credentials(os.Getenv("HEL_TOKENS"))
		return tokens, nil, err
	}
	raw, err := os.ReadFile(file)
	if err != nil {
		return nil, nil, err
	}
	var config struct {
		Tokens  json.RawMessage      `json:"tokens"`
		Expires map[string]time.Time `json:"expires"`
	}
	if json.Unmarshal(raw, &config) != nil {
		return nil, nil, errors.New("invalid credentials file")
	}
	tokens, err := credentials(string(config.Tokens))
	if err != nil {
		return nil, nil, err
	}
	if len(config.Expires) != len(tokens) {
		return nil, nil, errors.New("each account requires an expiration")
	}
	for _, actor := range tokens {
		if config.Expires[actor.ID].IsZero() {
			return nil, nil, errors.New("missing account expiration")
		}
	}
	return tokens, config.Expires, nil
}
