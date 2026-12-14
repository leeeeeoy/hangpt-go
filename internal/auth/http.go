package auth

import (
	"context"
	"encoding/hex"
	"errors"
	"log"
	"net/http"
	"strconv"
	"time"

	"github.com/alexedwards/argon2id"
	"github.com/jackc/pgx/v5"

	"github.com/hangpt/internal/auth/ratelimit"
	"github.com/hangpt/internal/db"
	"github.com/hangpt/internal/httpx"
	"github.com/hangpt/internal/requestctx"
)

type API struct {
	queries        *db.Queries
	key            []byte
	dummyHash      string
	loginLimit     *ratelimit.Policy
	hashSlots      chan struct{}
	verifyPassword func(password, hash string) (bool, error)
}

func New(
	queries *db.Queries,
	secret string,
	config ratelimit.Config,
	clock func() time.Time,
	maxConcurrentHashes int,
) (*API, error) {
	if maxConcurrentHashes < 1 {
		return nil, errors.New("password verification concurrency must be positive")
	}

	key, err := hex.DecodeString(secret)
	if err != nil || len(key) != 32 {
		return nil, errors.New("JWT_SECRET must be a 32-byte key encoded as 64 hex characters")
	}

	policy, err := ratelimit.New(config, clock, NormalizeUsername)
	if err != nil {
		return nil, err
	}

	hash, err := HashPassword("hangpt unused password")
	if err != nil {
		return nil, err
	}
	return &API{
		queries:        queries,
		key:            key,
		dummyHash:      hash,
		loginLimit:     policy,
		hashSlots:      make(chan struct{}, maxConcurrentHashes),
		verifyPassword: argon2id.ComparePasswordAndHash,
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

	username, validUsername := NormalizeUsername(input.Username)
	if !validUsername || input.Password == "" || len(input.Password) > MaxPasswordBytes {
		writeError(w, http.StatusUnauthorized, "invalid credentials")
		return
	}

	ctx := r.Context()
	ip, ok := requestctx.ClientIP(ctx)
	if !ok {
		writeError(w, http.StatusServiceUnavailable, "authentication unavailable")
		return
	}
	if stopLoginOnContextDone(ctx, w) {
		return
	}

	decision, err := a.loginLimit.TryTake(ip, username)
	// If cancellation arrived during evaluation, keep any debit already committed.
	if stopLoginOnContextDone(ctx, w) {
		return
	}
	if err != nil {
		log.Printf("login rate policy failed: %v", err)
		writeError(w, http.StatusServiceUnavailable, "authentication unavailable")
		return
	}

	loginLog := loginLogFromContext(ctx)
	if loginLog != nil {
		loginLog.RateDecision = decision
	}
	if !decision.Allowed {
		w.Header().Set("Retry-After", strconv.FormatInt(retryAfterSeconds(decision.RetryAfter), 10))
		writeError(w, http.StatusTooManyRequests, "too many login attempts")
		return
	}

	lookupCtx, cancel := context.WithTimeout(ctx, 2*time.Second)
	user, err := a.queries.GetLoginUser(lookupCtx, username)
	cancel()
	if stopLoginOnContextDone(ctx, w) {
		return
	}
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

	match, err := a.checkPassword(ctx, input.Password, hash)
	if stopLoginOnContextDone(ctx, w) {
		return
	}
	if errors.Is(err, errHashSlotsFull) {
		if loginLog != nil {
			loginLog.HashOutcome = "saturated"
		}
		writeError(w, http.StatusServiceUnavailable, "authentication unavailable")
		return
	}
	if err != nil && loginLog != nil {
		loginLog.HashOutcome = "error"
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

func stopLoginOnContextDone(ctx context.Context, w http.ResponseWriter) bool {
	err := ctx.Err()
	if err == context.DeadlineExceeded {
		writeError(w, http.StatusServiceUnavailable, "request deadline exceeded")
	}
	return err != nil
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
