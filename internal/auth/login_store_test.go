package auth

import (
	"context"
	"errors"
	"fmt"
	"testing"

	"github.com/jackc/pgx/v5"

	"github.com/hangpt/internal/db"
)

func TestSQLCLoginUserStore(t *testing.T) {
	for _, tc := range []struct {
		name      string
		scanErr   error
		wantUser  loginUser
		wantFound bool
		wantErr   error
	}{
		{name: "found", wantUser: loginUser{id: 42, passwordHash: "stored-hash"}, wantFound: true},
		{name: "absent", scanErr: fmt.Errorf("query: %w", pgx.ErrNoRows)},
		{name: "unavailable", scanErr: context.DeadlineExceeded, wantErr: context.DeadlineExceeded},
	} {
		t.Run(tc.name, func(t *testing.T) {
			ctx := t.Context()
			queries := db.New(testQueries{queryRow: func(gotCtx context.Context, sql string, args ...any) pgx.Row {
				if gotCtx != ctx || len(args) != 1 || args[0] != "alice" {
					t.Fatalf("unexpected lookup arguments: %v", args)
				}
				return testRow(func(dest ...any) error {
					*dest[0].(*int64) = 42
					*dest[1].(*string) = "stored-hash"
					return tc.scanErr
				})
			}})
			store := sqlcLoginUserStore{queries: queries}

			user, found, err := store.findLoginUser(ctx, "alice")
			if user != tc.wantUser || found != tc.wantFound || !errors.Is(err, tc.wantErr) {
				t.Fatalf("store returned ID %d, found %t, error %v", user.id, found, err)
			}
		})
	}
}
