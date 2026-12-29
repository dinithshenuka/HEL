// Package queue serves the human work queue from the HEL binary.
package queue

import (
	"embed"
	"net/http"
)

//go:embed index.html assets/*
var content embed.FS

func Handler() http.Handler {
	mux := http.NewServeMux()
	mux.HandleFunc("GET /{$}", func(w http.ResponseWriter, r *http.Request) {
		w.Header().Set("Content-Security-Policy", "default-src 'self'; frame-ancestors 'none'; object-src 'none'; base-uri 'none'; form-action 'none'")
		http.ServeFileFS(w, r, content, "index.html")
	})
	mux.Handle("GET /assets/", http.FileServerFS(content))
	return mux
}
