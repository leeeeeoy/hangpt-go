package auth

import (
	"context"
	"errors"
	"net/http"
	"net/netip"
	"strconv"
	"time"

	"github.com/hangpt/internal/auth/ratelimit"
	"github.com/hangpt/internal/db"
	"github.com/hangpt/internal/httpx"
	"github.com/hangpt/internal/requestctx"
)

type API struct {
	queries *db.Queries
	key     []byte
	login   *loginService
}

func New(
	queries *db.Queries,
	secret string,
	config ratelimit.Config,
	clock func() time.Time,
	maxConcurrentHashes int,
) (*API, error) {
	login, err := newLoginService(sqlcLoginUserStore{queries: queries}, secret, config, clock, maxConcurrentHashes)
	if err != nil {
		return nil, err
	}
	return &API{queries: queries, key: login.key, login: login}, nil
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

	ctx := r.Context()
	ip, ok := requestctx.ClientIP(ctx)
	if !ok {
		ip = netip.Addr{}
	}

	result, err := a.login.authenticate(ctx, ip, input.Username, input.Password, loginLogFromContext(ctx))
	switch {
	case err == nil:
		httpx.WriteJSON(w, http.StatusOK, struct {
			AccessToken string `json:"access_token"`
			TokenType   string `json:"token_type"`
			ExpiresIn   int64  `json:"expires_in"`
		}{AccessToken: result.token, TokenType: "Bearer", ExpiresIn: int64(tokenTTL / time.Second)})
	case errors.Is(err, context.Canceled):
		return
	case errors.Is(err, context.DeadlineExceeded):
		writeError(w, http.StatusServiceUnavailable, "request deadline exceeded")
	case errors.Is(err, errInvalidCredentials):
		writeError(w, http.StatusUnauthorized, "invalid credentials")
	case errors.Is(err, errLoginRateLimited):
		w.Header().Set("Retry-After", strconv.FormatInt(retryAfterSeconds(result.retryAfter), 10))
		writeError(w, http.StatusTooManyRequests, "too many login attempts")
	case errors.Is(err, errTokenSigning):
		writeError(w, http.StatusInternalServerError, "authentication unavailable")
	default:
		writeError(w, http.StatusServiceUnavailable, "authentication unavailable")
	}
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
