package access

import (
	"context"
	"errors"
	"net/netip"
	"testing"
	"time"
)

type fakeStore struct {
	blocked func(context.Context, netip.Addr) (bool, error)
	list    func(context.Context) ([]Rule, error)
	create  func(context.Context, netip.Prefix) (Rule, error)
	remove  func(context.Context, int64) (int64, error)
}

func (f fakeStore) IsBlocked(ctx context.Context, ip netip.Addr) (bool, error) {
	return f.blocked(ctx, ip)
}
func (f fakeStore) List(ctx context.Context) ([]Rule, error) { return f.list(ctx) }
func (f fakeStore) Create(ctx context.Context, network netip.Prefix) (Rule, error) {
	return f.create(ctx, network)
}
func (f fakeStore) Delete(ctx context.Context, id int64) (int64, error) { return f.remove(ctx, id) }

func TestServiceIsBlocked(t *testing.T) {
	failure := errors.New("store unavailable")
	for _, tc := range []struct {
		name               string
		storeBlocked, want bool
		err                error
	}{
		{name: "allowed"},
		{name: "blocked", storeBlocked: true, want: true},
		{name: "unavailable", storeBlocked: true, err: failure},
	} {
		t.Run(tc.name, func(t *testing.T) {
			service := New(fakeStore{blocked: func(_ context.Context, ip netip.Addr) (bool, error) {
				if ip != netip.MustParseAddr("198.51.100.4") {
					t.Fatalf("store IP = %s", ip)
				}
				return tc.storeBlocked, tc.err
			}})
			got, err := service.IsBlocked(t.Context(), netip.MustParseAddr("::ffff:198.51.100.4"))
			if got != tc.want || !errors.Is(err, tc.err) {
				t.Fatalf("blocked = %t, error = %v", got, err)
			}
		})
	}

	service := New(fakeStore{})
	for _, ip := range []netip.Addr{{}, netip.MustParseAddr("fe80::1%eth0")} {
		if _, err := service.IsBlocked(t.Context(), ip); !errors.Is(err, ErrInvalidIP) {
			t.Fatalf("invalid IP %s returned %v", ip, err)
		}
	}
}

func TestServiceCreateValidation(t *testing.T) {
	const clientIP = "::ffff:198.51.100.12"
	for _, tc := range []struct {
		name, cidr, ip, wantNetwork string
		wantErr                     error
	}{
		{"IPv4 host bits and whitespace", " 203.0.113.9/24 ", clientIP, "203.0.113.0/24", nil},
		{"IPv6 host bits", "2001:db8::f/64", clientIP, "2001:db8::/64", nil},
		{"invalid before missing IP", "203.0.113.9", "", "", ErrInvalidCIDR},
		{"mapped IPv6 network", "::ffff:203.0.113.0/120", clientIP, "", ErrInvalidCIDR},
		{"missing IP", "203.0.113.0/24", "", "", ErrInvalidIP},
		{"self-block uses masked range", "198.51.100.99/24", clientIP, "", ErrSelfBlock},
		{"IPv6 self-block", "2001:db8::ff/64", "2001:db8::1", "", ErrSelfBlock},
	} {
		t.Run(tc.name, func(t *testing.T) {
			var ip netip.Addr
			if tc.ip != "" {
				ip = netip.MustParseAddr(tc.ip)
			}
			calls := 0
			s := New(fakeStore{create: func(_ context.Context, p netip.Prefix) (Rule, error) {
				calls++
				if p.String() != tc.wantNetwork {
					t.Fatalf("stored network = %s, want %s", p, tc.wantNetwork)
				}
				return Rule{ID: 7, CIDR: p.String()}, nil
			}})
			rule, err := s.Create(t.Context(), tc.cidr, ip)
			if !errors.Is(err, tc.wantErr) {
				t.Fatalf("error = %v, want %v", err, tc.wantErr)
			}
			if tc.wantErr != nil && (calls != 0 || rule != (Rule{})) {
				t.Fatalf("failed validation reached the store or returned a rule")
			}
			if tc.wantErr == nil && (calls != 1 || rule.ID != 7 || rule.CIDR != tc.wantNetwork) {
				t.Fatalf("calls = %d, rule = %+v", calls, rule)
			}
		})
	}
}

func TestServiceStorageOutcomes(t *testing.T) {
	failure := errors.New("store unavailable")
	for _, tc := range []struct {
		createErr error
		deleteErr error
	}{
		{ErrRuleExists, ErrRuleNotFound},
		{failure, failure},
	} {
		s := New(fakeStore{
			list:   func(context.Context) ([]Rule, error) { return nil, failure },
			create: func(context.Context, netip.Prefix) (Rule, error) { return Rule{}, tc.createErr },
			remove: func(context.Context, int64) (int64, error) { return 0, tc.deleteErr },
		})
		if _, err := s.List(t.Context()); !errors.Is(err, failure) {
			t.Fatalf("list error = %v", err)
		}
		if _, err := s.Create(
			t.Context(),
			"203.0.113.0/24",
			netip.MustParseAddr("198.51.100.4"),
		); !errors.Is(
			err,
			tc.createErr,
		) {
			t.Fatalf("create error = %v", err)
		}
		if _, err := s.Delete(t.Context(), 7); !errors.Is(err, tc.deleteErr) {
			t.Fatalf("delete error = %v", err)
		}
	}
}

func TestServiceOperationContexts(t *testing.T) {
	type contextKey struct{}
	ip := netip.MustParseAddr("198.51.100.4")
	parent := context.WithValue(t.Context(), contextKey{}, "request")
	expired, cancel := context.WithDeadline(parent, time.Unix(1, 0))
	defer cancel()

	var child context.Context
	s := New(fakeStore{
		blocked: func(ctx context.Context, _ netip.Addr) (bool, error) { child = ctx; return false, nil },
		list:    func(ctx context.Context) ([]Rule, error) { child = ctx; return nil, nil },
		create:  func(ctx context.Context, _ netip.Prefix) (Rule, error) { child = ctx; return Rule{}, nil },
		remove:  func(ctx context.Context, _ int64) (int64, error) { child = ctx; return 7, nil },
	})
	for _, operation := range []struct {
		name string
		run  func(context.Context) error
	}{
		{"blocked", func(ctx context.Context) error { _, err := s.IsBlocked(ctx, ip); return err }},
		{"list", func(ctx context.Context) error { _, err := s.List(ctx); return err }},
		{"create", func(ctx context.Context) error { _, err := s.Create(ctx, "203.0.113.0/24", ip); return err }},
		{"delete", func(ctx context.Context) error { _, err := s.Delete(ctx, 7); return err }},
	} {
		t.Run(operation.name, func(t *testing.T) {
			for _, ctx := range []context.Context{parent, expired} {
				before := time.Now()
				if err := operation.run(ctx); err != nil {
					t.Fatal(err)
				}
				deadline, ok := child.Deadline()
				if !ok || child.Value(contextKey{}) != "request" {
					t.Fatal("store context missing deadline or parent value")
				}
				if parentDeadline, ok := ctx.Deadline(); ok {
					if !deadline.Equal(parentDeadline) {
						t.Fatalf("child deadline %v, parent %v", deadline, parentDeadline)
					}
				} else if deadline.Before(before.Add(2*time.Second)) || deadline.After(time.Now().Add(2*time.Second)) {
					t.Fatalf("unexpected operation deadline %v", deadline)
				}
				wantErr := ctx.Err()
				if wantErr == nil {
					wantErr = context.Canceled
				}
				if !errors.Is(child.Err(), wantErr) {
					t.Fatalf("child error %v, want %v", child.Err(), wantErr)
				}
			}
		})
	}
}
