package auth

import (
	"context"
	"encoding/hex"
	"errors"
	"log"
	"net/http"
	"time"

	"github.com/alexedwards/argon2id"
	"github.com/hangpt/internal/db"
	"github.com/hangpt/internal/httpx"
	"github.com/jackc/pgx/v5"
	"golang.org/x/time/rate"
)

type API struct {
	queries    *db.Queries
	key        []byte
	dummyHash  string
	loginLimit *rate.Limiter
}

func New(queries *db.Queries, secret string) (*API, error) {
	key, err := hex.DecodeString(secret)
	if err != nil || len(key) != 32 {
		return nil, errors.New("JWT_SECRET must be a 32-byte key encoded as 64 hex characters")
	}
	hash, err := HashPassword("hangpt unused password")
	if err != nil {
		return nil, err
	}
	return &API{
		queries:    queries,
		key:        key,
		dummyHash:  hash,
		loginLimit: rate.NewLimiter(1, 5),
	}, nil
}

func (a *API) Login(w http.ResponseWriter, r *http.Request) {
	w.Header().Set("Cache-Control", "no-store")
	var input struct {
		Username string `json:"username"`
		Password string `json:"password"`
	}
	switch httpx.DecodeJSON(w, r, 8*1024, &input) {
	case http.StatusUnsupportedMediaType:
		writeError(w, http.StatusUnsupportedMediaType, "application/json required")
		return
	case http.StatusBadRequest:
		writeError(w, http.StatusBadRequest, "invalid login request")
		return
	}
	if !a.loginLimit.Allow() {
		w.Header().Set("Retry-After", "1")
		writeError(w, http.StatusTooManyRequests, "too many login attempts")
		return
	}
	username, validUsername := NormalizeUsername(input.Username)
	if !validUsername || input.Password == "" || len(input.Password) > MaxPasswordBytes {
		writeError(w, http.StatusUnauthorized, "invalid credentials")
		return
	}
	ctx, cancel := context.WithTimeout(r.Context(), 2*time.Second)
	defer cancel()
	user, err := a.queries.GetLoginUser(ctx, username)
	found := err == nil
	if err != nil && !errors.Is(err, pgx.ErrNoRows) {
		log.Printf("login lookup failed: %v", err)
		writeError(w, http.StatusServiceUnavailable, "authentication unavailable")
		return
	}
	// Unknown users take the same password verification path as known users.
	hash := a.dummyHash
	if found {
		hash = user.PasswordHash
	}
	match, err := argon2id.ComparePasswordAndHash(input.Password, hash)
	if err != nil {
		log.Printf("password hash verification failed: %v", err)
	}
	if !found || !match || err != nil {
		writeError(w, http.StatusUnauthorized, "invalid credentials")
		return
	}

	token, err := signToken(a.key, user.ID, time.Now())
	if err != nil {
		log.Printf("access token signing failed: %v", err)
		writeError(w, http.StatusInternalServerError, "authentication unavailable")
		return
	}
	httpx.WriteJSON(w, http.StatusOK, struct {
		AccessToken string `json:"access_token"`
		TokenType   string `json:"token_type"`
		ExpiresIn   int64  `json:"expires_in"`
	}{AccessToken: token, TokenType: "Bearer", ExpiresIn: int64(tokenTTL / time.Second)})
}

func Me(w http.ResponseWriter, r *http.Request) {
	user, ok := UserFromContext(r.Context())
	if !ok {
		writeUnauthorized(w)
		return
	}
	httpx.WriteJSON(w, http.StatusOK, struct {
		ID       int64  `json:"id"`
		Username string `json:"username"`
		Role     string `json:"role"`
	}{ID: user.ID, Username: user.Username, Role: user.Role})
}

func writeUnauthorized(w http.ResponseWriter) {
	w.Header().Set("Cache-Control", "no-store")
	w.Header().Set("WWW-Authenticate", "Bearer")
	writeError(w, http.StatusUnauthorized, "authentication required")
}

func writeError(w http.ResponseWriter, status int, message string) {
	httpx.WriteJSON(w, status, struct {
		Error string `json:"error"`
	}{Error: message})
}

func retryAfterSeconds(delay time.Duration) int64 {
	if delay <= 0 {
		return 0
	}
	seconds := delay / time.Second
	if delay%time.Second != 0 {
		seconds++
	}
	return int64(seconds)
}
