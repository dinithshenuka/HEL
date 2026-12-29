package httpapi

import (
	"net/http"
	"net/http/httptest"
	"testing"
	"time"

	"github.com/d15labs/hel/internal/tasks"
)

func TestQueueSession(t *testing.T) {
	cfg := Config{BaseURL: "https://hel.example", Tokens: map[string]tasks.Actor{
		"human-secret": {ID: "ann", Role: "human"}, "agent-secret": {ID: "bot", Role: "agent"},
		"expired": {ID: "old", Role: "human"},
	}, Expires: map[string]time.Time{"old": time.Now().Add(-time.Minute)}}
	svc := tasks.New(tasks.NewMemoryStore())
	item, err := svc.Create(t.Context(), cfg.Tokens["agent-secret"], tasks.CreateInput{Title: "Check"}, "")
	if err != nil {
		t.Fatal(err)
	}
	router := New(svc, cfg)
	call := func(method, path, token string, cookie *http.Cookie, header bool, want int) *httptest.ResponseRecorder {
		t.Helper()
		req := httptest.NewRequest(method, "https://hel.example"+path, nil)
		if token != "" {
			req.Header.Set("Authorization", "Bearer "+token)
		}
		if cookie != nil {
			req.AddCookie(cookie)
		}
		if header {
			req.Header.Set("X-HEL-Queue", "1")
		}
		w := httptest.NewRecorder()
		router.ServeHTTP(w, req)
		if w.Code != want {
			t.Fatalf("%s %s: got %d want %d", method, path, w.Code, want)
		}
		return w
	}
	call("POST", "/v1/session", "expired", nil, true, 401)
	call("POST", "/v1/session", "agent-secret", nil, true, 403)
	call("POST", "/v1/session", "human-secret", nil, false, 403)
	res := call("POST", "/v1/session", "human-secret", nil, true, 200)
	c := res.Result().Cookies()[0]
	if !c.HttpOnly || !c.Secure || c.SameSite != http.SameSiteStrictMode || c.MaxAge != 1800 || c.Value == "human-secret" {
		t.Fatal("unsafe session")
	}
	call("GET", "/v1/me", "", c, true, 200)
	call("GET", "/v1/me", "", c, false, 401)
	call("POST", "/mcp", "", c, true, 401)
	call("POST", "/v1/session", "", c, true, 401)
	path := "/v1/tasks/" + item.ID + "/claim"
	call("POST", path, "", c, true, 401)
	req := httptest.NewRequest("POST", path, nil)
	req.Header.Set("X-HEL-Queue", "1")
	req.Header.Set("X-HEL-Actor", "ann")
	req.AddCookie(c)
	response := httptest.NewRecorder()
	router.ServeHTTP(response, req)
	if response.Code != 200 {
		t.Fatal(response.Body.String())
	}
	call("DELETE", "/v1/session", "", c, true, 200)
	call("GET", "/v1/me", "", c, true, 401)
}

func TestRequestLimits(t *testing.T) {
	a := newAccess(Config{Tokens: map[string]tasks.Actor{"one": {ID: "a", Role: "agent"}, "two": {ID: "b", Role: "agent"}}})
	r := httptest.NewRequest("GET", "/v1/me", nil)
	r.Header.Set("Authorization", "Bearer one")
	for range 30 {
		if _, code := a.authorize(r); code != 200 {
			t.Fatal(code)
		}
	}
	if _, code := a.authorize(r); code != 429 {
		t.Fatal(code)
	}
	r.Header.Set("Authorization", "Bearer two")
	if _, code := a.authorize(r); code != 200 {
		t.Fatal(code)
	}
}
