package main

import (
	"cmp"
	"context"
	"errors"
	"fmt"
	"io"
	"log"
	"log/slog"
	"net"
	"net/http"
	"net/netip"
	"net/url"
	"os"
	"strings"
	"time"

	"github.com/hangpt/internal/auth"
	"github.com/hangpt/internal/db"
	"github.com/jackc/pgx/v5"
	"github.com/jackc/pgx/v5/pgxpool"
)

func main() {
	if err := run(); err != nil {
		log.Fatal(err)
	}
}

func run() error {
	pool, err := openDB()
	if err != nil {
		return err
	}
	defer pool.Close()
	queries := db.New(pool)

	if len(os.Args) > 1 {
		if len(os.Args) == 3 && os.Args[1] == "create-admin" {
			return createAdmin(queries, os.Args[2], os.Stdin)
		}
		return errors.New("usage: hangpt [create-admin <username>]")
	}

	appPort := os.Getenv("APP_PORT")
	if appPort == "" {
		return errors.New("APP_PORT must be set")
	}
	var trustedProxy netip.Addr
	if value := os.Getenv("TRUSTED_PROXY_IP"); value != "" {
		trustedProxy, err = netip.ParseAddr(value)
		if err != nil || trustedProxy.Zone() != "" {
			return errors.New("TRUSTED_PROXY_IP must be a single IP address")
		}
		trustedProxy = trustedProxy.Unmap()
	}
	publicHost := os.Getenv("APP_PUBLIC_HOST")
	if publicHost != "" {
		origin, err := url.Parse("https://" + publicHost)
		if err != nil || !trustedProxy.IsValid() || origin.Hostname() != publicHost {
			return errors.New("APP_PUBLIC_HOST requires a hostname and a trusted proxy")
		}
	}
	authAPI, err := auth.New(queries, os.Getenv("JWT_SECRET"))
	if err != nil {
		return err
	}
	mux := http.NewServeMux()
	logger := slog.New(slog.NewJSONHandler(os.Stdout, nil))
	recent := new(recentRequests)
	authAPI.Register(mux)
	admin := adminAPI{queries: queries, recent: recent, logger: logger, trustedProxy: trustedProxy}
	admin.register(mux, authAPI)
	registerWeb(mux)
	mux.HandleFunc("GET /healthz", func(w http.ResponseWriter, r *http.Request) {
		ctx, cancel := context.WithTimeout(r.Context(), 2*time.Second)
		defer cancel()

		if _, err := queries.CheckConnection(ctx); err != nil {
			http.Error(w, "database unavailable", http.StatusServiceUnavailable)
			return
		}
		w.Header().Set("Content-Type", "text/plain; charset=utf-8")
		_, _ = w.Write([]byte("ok\n"))
	})

	server := &http.Server{
		Addr:              net.JoinHostPort(cmp.Or(os.Getenv("APP_HOST"), "127.0.0.1"), appPort),
		Handler:           logRequests(enforceAccess(mux, queries, trustedProxy, publicHost), logger, recent),
		ReadHeaderTimeout: 5 * time.Second,
		ReadTimeout:       5 * time.Second,
		WriteTimeout:      10 * time.Second,
		IdleTimeout:       time.Minute,
		MaxHeaderBytes:    16 * 1024,
	}
	log.Printf("starting HTTP server at %s", server.Addr)
	return server.ListenAndServe()
}

func openDB() (*pgxpool.Pool, error) {
	for _, key := range []string{"POSTGRES_PORT", "POSTGRES_DB", "POSTGRES_USER", "POSTGRES_PASSWORD"} {
		if os.Getenv(key) == "" {
			return nil, fmt.Errorf("%s must be set", key)
		}
	}

	dbHost := cmp.Or(os.Getenv("POSTGRES_HOST"), "127.0.0.1")
	dsn := url.URL{
		Scheme:   "postgres",
		Host:     net.JoinHostPort(dbHost, os.Getenv("POSTGRES_PORT")),
		User:     url.UserPassword(os.Getenv("POSTGRES_USER"), os.Getenv("POSTGRES_PASSWORD")),
		Path:     "/" + os.Getenv("POSTGRES_DB"),
		RawQuery: "sslmode=disable",
	}
	config, err := pgxpool.ParseConfig(dsn.String())
	if err != nil {
		return nil, errors.New("invalid PostgreSQL connection settings")
	}
	config.ConnConfig.ConnectTimeout = 3 * time.Second
	return pgxpool.NewWithConfig(context.Background(), config)
}

func createAdmin(queries *db.Queries, username string, input io.Reader) error {
	username = strings.ToLower(username)
	if !auth.ValidUsername(username) {
		return errors.New("username must be 3–64 ASCII letters, digits, dots, underscores or hyphens and start with a letter or digit")
	}

	password, err := io.ReadAll(io.LimitReader(input, auth.MaxPasswordBytes+3))
	if err != nil {
		return fmt.Errorf("read admin password from stdin: %w", err)
	}
	value := strings.TrimSuffix(string(password), "\n")
	value = strings.TrimSuffix(value, "\r")
	hash, err := auth.HashPassword(value)
	if err != nil {
		return err
	}

	ctx, cancel := context.WithTimeout(context.Background(), 5*time.Second)
	defer cancel()
	id, err := queries.CreateAdmin(ctx, db.CreateAdminParams{Username: username, PasswordHash: hash})
	if errors.Is(err, pgx.ErrNoRows) {
		return errors.New("username already exists")
	}
	if err != nil {
		return fmt.Errorf("create admin: %w", err)
	}
	fmt.Printf("created admin %s (id %d)\n", username, id)
	return nil
}
