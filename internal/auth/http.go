package auth

import (
	"context"
	"encoding/hex"
	"encoding/json"
	"errors"
	"io"
	"log"
	"mime"
	"net/http"
	"strings"
	"time"

	"github.com/alexedwards/argon2id"
	"github.com/hangpt/internal/db"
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
		queries:   queries,
		key:       key,
		dummyHash: hash,
		// shortcut: one rate limit per local API instance. Use shared account and client limits before public deployment.
		loginLimit: rate.NewLimiter(1, 5),
	}, nil
}

func (a *API) Register(mux *http.ServeMux) {
	mux.HandleFunc("POST /auth/login", a.login)
	mux.HandleFunc("GET /users/me", a.me)
}

func (a *API) login(w http.ResponseWriter, r *http.Request) {
	w.Header().Set("Cache-Control", "no-store")
	mediaType, _, err := mime.ParseMediaType(r.Header.Get("Content-Type"))
	if err != nil || mediaType != "application/json" {
		writeError(w, http.StatusUnsupportedMediaType, "application/json required")
		return
	}
	var input struct {
		Username string `json:"username"`
		Password string `json:"password"`
	}
	decoder := json.NewDecoder(http.MaxBytesReader(w, r.Body, 8*1024))
	decoder.DisallowUnknownFields()
	if err := decoder.Decode(&input); err != nil || decoder.Decode(new(any)) != io.EOF {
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
	writeJSON(w, http.StatusOK, struct {
		AccessToken string `json:"access_token"`
		TokenType   string `json:"token_type"`
		ExpiresIn   int64  `json:"expires_in"`
	}{AccessToken: token, TokenType: "Bearer", ExpiresIn: int64(tokenTTL / time.Second)})
}

func (a *API) me(w http.ResponseWriter, r *http.Request) {
	user, ok := a.currentUser(w, r)
	if !ok {
		return
	}
	writeJSON(w, http.StatusOK, struct {
		ID       int64  `json:"id"`
		Username string `json:"username"`
		Role     string `json:"role"`
	}{ID: user.ID, Username: user.Username, Role: user.Role})
}

func (a *API) RequireAdmin(next func(http.ResponseWriter, *http.Request, int64)) http.HandlerFunc {
	return func(w http.ResponseWriter, r *http.Request) {
		user, ok := a.currentUser(w, r)
		if !ok {
			return
		}
		if user.Role != "ADMIN" {
			writeError(w, http.StatusForbidden, "administrator access required")
			return
		}
		next(w, r, user.ID)
	}
}

func (a *API) currentUser(w http.ResponseWriter, r *http.Request) (db.GetUserProfileRow, bool) {
	w.Header().Set("Cache-Control", "no-store")
	headers := r.Header.Values("Authorization")
	if len(headers) != 1 {
		writeUnauthorized(w)
		return db.GetUserProfileRow{}, false
	}
	fields := strings.Fields(headers[0])
	if len(fields) != 2 || !strings.EqualFold(fields[0], "Bearer") {
		writeUnauthorized(w)
		return db.GetUserProfileRow{}, false
	}
	userID, err := verifyToken(a.key, fields[1])
	if err != nil {
		writeUnauthorized(w)
		return db.GetUserProfileRow{}, false
	}

	ctx, cancel := context.WithTimeout(r.Context(), 2*time.Second)
	defer cancel()
	user, err := a.queries.GetUserProfile(ctx, userID)
	if errors.Is(err, pgx.ErrNoRows) {
		writeUnauthorized(w)
		return db.GetUserProfileRow{}, false
	}
	if err != nil {
		log.Printf("user profile lookup failed: %v", err)
		writeError(w, http.StatusServiceUnavailable, "user information unavailable")
		return db.GetUserProfileRow{}, false
	}
	return user, true
}

func writeUnauthorized(w http.ResponseWriter) {
	w.Header().Set("WWW-Authenticate", "Bearer")
	writeError(w, http.StatusUnauthorized, "authentication required")
}

func writeError(w http.ResponseWriter, status int, message string) {
	writeJSON(w, status, struct {
		Error string `json:"error"`
	}{Error: message})
}

func writeJSON(w http.ResponseWriter, status int, data any) {
	w.Header().Set("Content-Type", "application/json")
	w.WriteHeader(status)
	_ = json.NewEncoder(w).Encode(data)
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
