package jobs

import (
	"crypto/hmac"
	"crypto/sha256"
	"encoding/hex"
	"io"
	"net/http"
	"net/http/httptest"
	"strings"
	"testing"

	"github.com/d15labs/hel/internal/tasks"
)

func TestSignedDelivery(t *testing.T) {
	secret := strings.Repeat("s", 32)
	server := httptest.NewTLSServer(http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		body, err := io.ReadAll(r.Body)
		if err != nil {
			t.Error(err)
		}
		stamp := r.Header.Get("X-HEL-Timestamp")
		mac := hmac.New(sha256.New, []byte(secret))
		mac.Write([]byte(stamp + "."))
		mac.Write(body)
		expected := "sha256=" + hex.EncodeToString(mac.Sum(nil))
		if stamp == "" || expected != r.Header.Get("X-HEL-Signature") || r.Header.Get("Idempotency-Key") != "task" {
			t.Error("invalid delivery headers")
		}
		w.WriteHeader(http.StatusNoContent)
	}))
	defer server.Close()
	hook, err := NewWebhook(server.URL, secret)
	if err != nil {
		t.Fatal(err)
	}
	hook.client.Transport = server.Client().Transport
	if !hook.send(t.Context(), tasks.Task{ID: "task", Status: "approved"}) {
		t.Fatal("delivery failed")
	}
}
