package main

import (
	"github.com/d15labs/hel/internal/httpapi"
	"os"
	"strings"
	"testing"
)

func TestTransport(t *testing.T) {
	for _, tc := range []struct {
		host, base, cert, key string
		container, ok         bool
	}{
		{"0.0.0.0", "http://hel.example", "", "", false, false},
		{"0.0.0.0", "https://hel.example", "", "", false, false},
		{"0.0.0.0", "https://hel.example", "cert", "key", false, true},
		{"127.0.0.1", "https://hel.example", "", "", false, true},
		{"127.0.0.1", "http://hel.example", "", "", false, false},
		{"0.0.0.0", "http://127.0.0.1:8080", "", "", true, true},
		{"0.0.0.0", "http://hel.example", "", "", true, false},
	} {
		cfg := httpapi.Config{BaseURL: tc.base}
		if err := validateTransport(&cfg, tc.host, tc.cert, tc.key, tc.container); (err == nil) != tc.ok {
			t.Errorf("%+v: %v", tc, err)
		}
	}
}

func TestCredentialFile(t *testing.T) {
	path := t.TempDir() + "/tokens.json"
	raw := `{"tokens":{"agent":{"bot":"` + strings.Repeat("x", 32) + `"},"human":{"ann":"` + strings.Repeat("y", 32) + `"}},"expires":{"ann":"2030-01-01T00:00:00Z","bot":"2030-01-01T00:00:00Z"}}`
	if err := os.WriteFile(path, []byte(raw), 0600); err != nil {
		t.Fatal(err)
	}
	tokens, expires, err := loadCredentials(path)
	if err != nil || len(tokens) != 2 || expires["bot"].Year() != 2030 {
		t.Fatal("invalid credential load", err)
	}
	if err := os.WriteFile(path, []byte(strings.Replace(raw, `"bot":"2030`, `"unknown":"2030`, 1)), 0600); err != nil {
		t.Fatal(err)
	}
	if _, _, err := loadCredentials(path); err == nil {
		t.Fatal("accepted missing expiration")
	}
	withAdmin := `{"tokens":{"agent":{"bot":"` + strings.Repeat("x", 32) + `"},"human":{"ann":"` + strings.Repeat("y", 32) + `"},"admin":{"root":"` + strings.Repeat("z", 32) + `"}},"expires":{"ann":"2030-01-01T00:00:00Z","bot":"2030-01-01T00:00:00Z","root":"2030-01-01T00:00:00Z"}}`
	if err := os.WriteFile(path, []byte(withAdmin), 0600); err != nil {
		t.Fatal(err)
	}
	tokens, _, err = loadCredentials(path)
	if err != nil || len(tokens) != 3 || tokens[strings.Repeat("z", 32)].Role != "admin" {
		t.Fatalf("failed to load admin credentials: %v %+v", err, tokens)
	}
}
