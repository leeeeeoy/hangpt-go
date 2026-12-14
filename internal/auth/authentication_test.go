package auth

import (
	"context"
	"net/http"
	"net/http/httptest"
	"testing"
	"time"

	"github.com/jackc/pgx/v5"

	"github.com/hangpt/internal/db"
	"github.com/hangpt/internal/requestctx"
)

func TestAuthenticationPassesUserAndPreservesContext(t *testing.T) {
	ctx, cancel := context.WithTimeout(t.Context(), time.Minute)
	defer cancel()
	deadline, _ := ctx.Deadline()
	q := db.New(testQueries{queryRow: func(queryCtx context.Context, _ string, args ...any) pgx.Row {
		queryDeadline, ok := queryCtx.Deadline()
		if !ok || !queryDeadline.Before(deadline) || args[0] != int64(7) || requestctx.ID(queryCtx) != "request-7" {
			t.Fatal("profile lookup lost request context or its shorter DB deadline")
		}
		return testRow(func(dest ...any) error {
			*dest[0].(*int64) = 7
			*dest[1].(*string) = "alice"
			*dest[2].(*string) = "ADMIN"
			return nil
		})
	}})
	api := newTestAPI(t, q, loginTestConfig(), time.Now)
	token, err := signToken(api.key, 7, time.Now())
	if err != nil {
		t.Fatal(err)
	}
	r := httptest.NewRequestWithContext(requestctx.WithID(ctx, "request-7"), http.MethodGet, "/admin/requests", nil)
	r.Header.Set("Authorization", "Bearer "+token)
	res := httptest.NewRecorder()
	api.Authenticate(RequireAdmin(http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		user, ok := UserFromContext(r.Context())
		if !ok || user.ID != 7 || user.Username != "alice" || user.Role != "ADMIN" ||
			requestctx.ID(r.Context()) != "request-7" {
			t.Fatalf("unexpected context user: %+v", user)
		}
		childDeadline, ok := r.Context().Deadline()
		if !ok || !childDeadline.Equal(deadline) || r.Context().Err() != nil {
			t.Fatal("profile timeout leaked into handler")
		}
		cancel()
		select {
		case <-r.Context().Done():
		default:
			t.Fatal("cancellation did not reach the handler")
		}
		w.WriteHeader(http.StatusNoContent)
	}))).ServeHTTP(res, r)
	if res.Code != http.StatusNoContent || res.Header().Get("Cache-Control") != "no-store" {
		t.Fatalf("status %d, headers %v", res.Code, res.Header())
	}
}

func TestAuthenticationAndAuthorizationFailClosed(t *testing.T) {
	var role = "USER"
	var profileErr error
	lookups := 0
	q := db.New(testQueries{queryRow: func(_ context.Context, _ string, _ ...any) pgx.Row {
		lookups++
		return testRow(func(dest ...any) error {
			*dest[0].(*int64) = 7
			*dest[1].(*string) = "alice"
			*dest[2].(*string) = role
			return profileErr
		})
	}})
	api := newTestAPI(t, q, loginTestConfig(), time.Now)
	token, err := signToken(api.key, 7, time.Now())
	if err != nil {
		t.Fatal(err)
	}
	valid := "Bearer " + token
	protected := RequireAdmin(http.HandlerFunc(func(http.ResponseWriter, *http.Request) {
		t.Error("request reached protected handler")
	}))
	for _, tc := range []struct {
		name      string
		auth      []string
		err       error
		status    int
		lookups   int
		adminOnly bool
	}{
		{"missing bearer", nil, nil, 401, 0, false},
		{"invalid JWT", []string{"Bearer invalid"}, nil, 401, 0, false},
		{"duplicated bearer", []string{valid, valid}, nil, 401, 0, false},
		{"deleted account", []string{valid}, pgx.ErrNoRows, 401, 1, false},
		{"profile lookup failed", []string{valid}, context.DeadlineExceeded, 503, 1, false},
		{"user is not admin", []string{valid}, nil, 403, 1, false},
		{"admin middleware without identity", []string{valid}, nil, 401, 0, true},
	} {
		t.Run(tc.name, func(t *testing.T) {
			profileErr, lookups = tc.err, 0
			r := httptest.NewRequestWithContext(t.Context(), http.MethodGet, "/admin/requests", nil)
			r.Header["Authorization"] = tc.auth
			res := httptest.NewRecorder()
			handler := protected
			if !tc.adminOnly {
				handler = api.Authenticate(handler)
			}
			handler.ServeHTTP(res, r)
			if res.Code != tc.status || lookups != tc.lookups || res.Header().Get("Cache-Control") != "no-store" ||
				(res.Header().Get("WWW-Authenticate") == "Bearer") != (tc.status == 401) {
				t.Fatalf("status %d, headers %v, lookups %d", res.Code, res.Header(), lookups)
			}
		})
	}
}
