package postgres

import (
	"context"
	"errors"
	"fmt"
	"net/netip"
	"slices"
	"strings"
	"testing"

	"github.com/jackc/pgx/v5"

	"github.com/hangpt/internal/access"
	"github.com/hangpt/internal/db"
)

type fakeDB struct {
	db.DBTX
	row  func(context.Context, string, ...any) pgx.Row
	list func(context.Context, string, ...any) (pgx.Rows, error)
}

func (f fakeDB) QueryRow(ctx context.Context, query string, args ...any) pgx.Row {
	return f.row(ctx, query, args...)
}

func (f fakeDB) Query(ctx context.Context, query string, args ...any) (pgx.Rows, error) {
	return f.list(ctx, query, args...)
}

type scanRow func(...any) error

func (f scanRow) Scan(dest ...any) error { return f(dest...) }

type ruleRows struct {
	pgx.Rows
	rules  []access.Rule
	next   int
	closed bool
	err    error
}

func (r *ruleRows) Next() bool {
	r.next++
	return r.next <= len(r.rules)
}

func (r *ruleRows) Scan(dest ...any) error {
	rule := r.rules[r.next-1]
	*dest[0].(*int64), *dest[1].(*string) = rule.ID, rule.CIDR
	return nil
}

func (r *ruleRows) Close()     { r.closed = true }
func (r *ruleRows) Err() error { return r.err }

func TestStoreRowOperations(t *testing.T) {
	ctx := t.Context()
	failure := errors.New("store fixture failure")
	absent := fmt.Errorf("row: %w", pgx.ErrNoRows)
	ip := netip.MustParseAddr("2001:db8::2")
	prefix := netip.MustParsePrefix("2001:db8::/64")
	rule := access.Rule{ID: 12, CIDR: "2001:db8:0:0::/64"}

	for _, tc := range []struct {
		name, query string
		arg         any
		dbErr       error
		wantErr     error
	}{
		{"block lookup", "IsAddressBlocked", ip.String(), nil, nil},
		{"lookup failure", "IsAddressBlocked", ip.String(), failure, failure},
		{"create", "CreateAccessRule", prefix.String(), nil, nil},
		{"duplicate", "CreateAccessRule", prefix.String(), absent, access.ErrRuleExists},
		{"create failure", "CreateAccessRule", prefix.String(), failure, failure},
		{"delete", "DeleteAccessRule", int64(7), nil, nil},
		{"absent", "DeleteAccessRule", int64(7), absent, access.ErrRuleNotFound},
		{"delete failure", "DeleteAccessRule", int64(7), failure, failure},
	} {
		t.Run(tc.name, func(t *testing.T) {
			store := New(db.New(fakeDB{row: func(gotCtx context.Context, query string, args ...any) pgx.Row {
				if gotCtx != ctx || !strings.HasPrefix(query, "-- name: "+tc.query+" ") ||
					len(args) != 1 || args[0] != tc.arg {
					t.Fatalf("unexpected query or arguments %v", args)
				}
				return scanRow(func(dest ...any) error {
					if tc.dbErr != nil {
						return tc.dbErr
					}
					switch tc.query {
					case "IsAddressBlocked":
						*dest[0].(*bool) = true
					case "CreateAccessRule":
						*dest[0].(*int64), *dest[1].(*string) = rule.ID, rule.CIDR
					case "DeleteAccessRule":
						*dest[0].(*int64) = rule.ID
					}
					return nil
				})
			}}))
			switch tc.query {
			case "IsAddressBlocked":
				got, err := store.IsBlocked(ctx, ip)
				if !errors.Is(err, tc.wantErr) || got != (tc.wantErr == nil) {
					t.Fatalf("blocked = %t, error = %v", got, err)
				}
			case "CreateAccessRule":
				got, err := store.Create(ctx, prefix)
				if !errors.Is(err, tc.wantErr) || (tc.wantErr == nil && got != rule) {
					t.Fatalf("rule = %+v, error = %v", got, err)
				}
			case "DeleteAccessRule":
				got, err := store.Delete(ctx, 7)
				if !errors.Is(err, tc.wantErr) || (tc.wantErr == nil && got != rule.ID) {
					t.Fatalf("deleted ID = %d, error = %v", got, err)
				}
			}
		})
	}
}

func TestStoreListPreservesOrderAndPropagatesError(t *testing.T) {
	rules := []access.Rule{{ID: 5, CIDR: "203.0.113.0/24"}, {ID: 11, CIDR: "2001:db8::/32"}}
	failure := errors.New("row iteration failure")
	for _, rowErr := range []error{nil, failure} {
		rows := &ruleRows{rules: rules, err: rowErr}
		store := New(db.New(fakeDB{list: func(_ context.Context, query string, args ...any) (pgx.Rows, error) {
			if !strings.HasPrefix(query, "-- name: ListAccessRules ") || len(args) != 0 {
				t.Fatal("unexpected rule list query")
			}
			return rows, nil
		}}))
		got, err := store.List(t.Context())
		if !rows.closed || !errors.Is(err, rowErr) || (err == nil && !slices.Equal(got, rules)) ||
			(err != nil && got != nil) {
			t.Fatalf("rules = %+v, closed = %t, error = %v", got, rows.closed, err)
		}
	}
}
