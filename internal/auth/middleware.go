package auth

import (
	"context"
	"errors"
	"log"
	"net/http"
	"strings"
	"time"

	"github.com/jackc/pgx/v5"

	"github.com/hangpt/internal/db"
)

func (a *API) Authenticate(next http.Handler) http.Handler {
	return http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		user, ok := a.currentUser(w, r)
		if !ok {
			return
		}
		next.ServeHTTP(w, r.WithContext(context.WithValue(r.Context(), currentUserKey{}, user)))
	})
}

func RequireAdmin(next http.Handler) http.Handler {
	return http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		user, ok := UserFromContext(r.Context())
		if !ok {
			writeUnauthorized(w)
			return
		}
		if user.Role != "ADMIN" {
			writeError(w, http.StatusForbidden, "administrator access required")
			return
		}
		next.ServeHTTP(w, r)
	})
}

type currentUserKey struct{}

func UserFromContext(ctx context.Context) (db.GetUserProfileRow, bool) {
	user, ok := ctx.Value(currentUserKey{}).(db.GetUserProfileRow)
	return user, ok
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
