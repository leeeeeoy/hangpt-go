package main

import (
	"context"
	"log/slog"
	"net/http"
	"net/netip"
	"time"

	"github.com/hangpt/internal/access"
	"github.com/hangpt/internal/access/postgres"
	"github.com/hangpt/internal/auth"
	"github.com/hangpt/internal/db"
)

func newHTTPHandler(
	queries *db.Queries,
	authAPI *auth.API,
	trustedProxy netip.Addr,
	publicHost string,
	logger *slog.Logger,
) http.Handler {
	mux := http.NewServeMux()
	recent := new(recentRequests)
	accessService := access.New(postgres.New(queries))

	// Public routes still pass through the connection access policy.
	registerWeb(mux)
	mux.HandleFunc("GET /healthz", func(w http.ResponseWriter, r *http.Request) {
		ctx, cancel := context.WithTimeout(r.Context(), 2*time.Second)
		defer cancel()
		if _, err := queries.CheckConnection(ctx); err != nil {
			http.Error(w, "database unavailable", http.StatusServiceUnavailable)
			return
		}
		w.Header().Set("Content-Type", "text/plain; charset=utf-8")
		//nolint:errcheck // A failed write cannot be recovered by sending another probe response.
		_, _ = w.Write([]byte("ok\n"))
	})
	mux.HandleFunc("POST /auth/login", authAPI.Login)

	// Authenticated and administrator routes use the same profile lookup.
	mux.Handle("GET /users/me", authAPI.Authenticate(http.HandlerFunc(auth.Me)))
	adminAPI{access: accessService, recent: recent, logger: logger}.register(mux, authAPI)

	return logRequests(mux, logger, recent)(enforceAccess(accessService, trustedProxy, publicHost)(mux))
}
