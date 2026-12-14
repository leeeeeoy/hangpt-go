package main

import (
	"embed"
	"net/http"
)

//go:embed web/index.html assets/*.css assets/*.js
var webFiles embed.FS

func registerWeb(mux *http.ServeMux) {
	mux.HandleFunc("GET /{$}", func(w http.ResponseWriter, r *http.Request) {
		w.Header().Set(
			"Content-Security-Policy",
			"default-src 'none'; script-src 'self'; style-src 'self'; connect-src 'self'; frame-ancestors 'none'; base-uri 'none'; form-action 'none'",
		)
		w.Header().Set("X-Content-Type-Options", "nosniff")
		w.Header().Set("Cache-Control", "no-store")
		http.ServeFileFS(w, r, webFiles, "web/index.html")
	})
	for _, path := range []string{"assets/login.css", "assets/login.js", "assets/admin.css", "assets/admin.js"} {
		mux.HandleFunc("GET /"+path, func(w http.ResponseWriter, r *http.Request) {
			w.Header().Set("X-Content-Type-Options", "nosniff")
			http.ServeFileFS(w, r, webFiles, path)
		})
	}
}
