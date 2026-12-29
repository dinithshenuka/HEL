package main

import (
	"os"
	"strings"
	"testing"
)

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
}
