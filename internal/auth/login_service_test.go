package auth

import (
	"context"
	"errors"
	"net/netip"
	"strings"
	"testing"
	"time"
)

type testLoginStore func(context.Context, string) (loginUser, bool, error)

func (f testLoginStore) findLoginUser(ctx context.Context, username string) (loginUser, bool, error) {
	return f(ctx, username)
}

func TestLoginServiceCredentials(t *testing.T) {
	for _, tc := range []struct {
		name     string
		found    bool
		match    bool
		storeErr error
		wantErr  error
	}{
		{name: "known and matching", found: true, match: true},
		{name: "unknown even if dummy matches", match: true, wantErr: errInvalidCredentials},
		{name: "known but mismatch", found: true, wantErr: errInvalidCredentials},
		{name: "lookup failure", storeErr: errors.New("fixture database failure"), wantErr: errLoginUnavailable},
		{name: "lookup deadline", storeErr: context.DeadlineExceeded, wantErr: errLoginUnavailable},
	} {
		t.Run(tc.name, func(t *testing.T) {
			var lookups, hashes int
			store := testLoginStore(func(_ context.Context, username string) (loginUser, bool, error) {
				lookups++
				if username != "alice" {
					t.Fatalf("store received username %q", username)
				}
				if tc.storeErr != nil || !tc.found {
					return loginUser{}, false, tc.storeErr
				}
				return loginUser{id: 42, passwordHash: "stored-hash"}, true, nil
			})
			service, err := newLoginService(store, strings.Repeat("ab", 32), loginTestConfig(), time.Now, 2)
			if err != nil {
				t.Fatal(err)
			}
			service.verifyPassword = func(password, hash string) (bool, error) {
				hashes++
				wantHash := service.dummyHash
				if tc.found {
					wantHash = "stored-hash"
				}
				if password != "fixture" || hash != wantHash {
					t.Fatal("verifier received the wrong password or hash")
				}
				return tc.match, nil
			}

			observation := new(LoginLog)
			result, err := service.authenticate(
				t.Context(),
				netip.MustParseAddr("192.0.2.1"),
				"ALICE",
				"fixture",
				observation,
			)
			if !errors.Is(err, tc.wantErr) || lookups != 1 || !observation.RateDecision.Allowed {
				t.Fatalf("login error %v, lookups %d, observation %+v", err, lookups, observation)
			}
			wantHashes := 1
			if tc.storeErr != nil {
				wantHashes = 0
			}
			if hashes != wantHashes {
				t.Fatalf("verifier calls = %d, want %d", hashes, wantHashes)
			}
			if tc.wantErr == nil {
				if id, err := verifyToken(service.key, result.token); err != nil || id != 42 {
					t.Fatalf("issued token subject = %d, error = %v", id, err)
				}
			} else if result.token != "" {
				t.Fatal("failed login issued a token")
			}
		})
	}
}

func TestLoginServiceRequestContextPrecedence(t *testing.T) {
	store := testLoginStore(func(context.Context, string) (loginUser, bool, error) {
		t.Fatal("invalid or completed request reached the store")
		return loginUser{}, false, nil
	})
	service, err := newLoginService(store, strings.Repeat("ab", 32), loginTestConfig(), time.Now, 2)
	if err != nil {
		t.Fatal(err)
	}
	canceled, cancel := context.WithCancel(t.Context())
	cancel()
	expired, cancelDeadline := context.WithDeadline(t.Context(), time.Unix(1, 0))
	defer cancelDeadline()
	ip := netip.MustParseAddr("192.0.2.1")

	for _, tc := range []struct {
		name     string
		ctx      context.Context
		ip       netip.Addr
		password string
		wantErr  error
	}{
		{"credentials before IP and cancellation", canceled, netip.Addr{}, "", errInvalidCredentials},
		{"IP before cancellation", canceled, netip.Addr{}, "fixture", errMissingClientIP},
		{"request canceled", canceled, ip, "fixture", context.Canceled},
		{"request deadline", expired, ip, "fixture", context.DeadlineExceeded},
	} {
		t.Run(tc.name, func(t *testing.T) {
			observation := new(LoginLog)
			result, err := service.authenticate(tc.ctx, tc.ip, "alice", tc.password, observation)
			if !errors.Is(err, tc.wantErr) || result != (loginResult{}) || *observation != (LoginLog{}) {
				t.Fatalf("login error %v, observation %+v", err, observation)
			}
		})
	}
}

func TestLoginServiceDistinguishesSaturationAndRateLimit(t *testing.T) {
	lookups := 0
	store := testLoginStore(func(context.Context, string) (loginUser, bool, error) {
		lookups++
		return loginUser{}, false, nil
	})
	config := loginTestConfig()
	config.GlobalBurst = 1

	service, err := newLoginService(
		store,
		strings.Repeat("ab", 32),
		config,
		func() time.Time { return time.Unix(10, 0) },
		1,
	)
	if err != nil {
		t.Fatal(err)
	}
	service.verifyPassword = func(_, _ string) (bool, error) {
		t.Fatal("saturated or limited request reached the verifier")
		return false, nil
	}

	service.hashSlots <- struct{}{}
	defer func() { <-service.hashSlots }()
	ip := netip.MustParseAddr("192.0.2.1")
	observation := new(LoginLog)
	result, err := service.authenticate(t.Context(), ip, "alice", "fixture", observation)
	if !errors.Is(err, errHashSlotsFull) || result != (loginResult{}) || lookups != 1 ||
		observation.HashOutcome != "saturated" || !observation.RateDecision.Allowed {
		t.Fatalf("saturated login error %v, lookups %d, observation %+v", err, lookups, observation)
	}

	observation = new(LoginLog)
	result, err = service.authenticate(t.Context(), ip, "alice", "fixture", observation)
	if !errors.Is(err, errLoginRateLimited) || result.retryAfter != time.Second || result.token != "" ||
		lookups != 1 || observation.HashOutcome != "" || observation.RateDecision.Allowed ||
		observation.RateDecision.RetryAfter != result.retryAfter {
		t.Fatalf(
			"limited login error %v, retry %s, lookups %d, observation %+v",
			err,
			result.retryAfter,
			lookups,
			observation,
		)
	}
}

func TestLoginServiceCancellationDuringLookupTakesPriority(t *testing.T) {
	ctx, cancel := context.WithCancel(t.Context())
	defer cancel()
	store := testLoginStore(func(context.Context, string) (loginUser, bool, error) {
		cancel()
		return loginUser{}, false, context.DeadlineExceeded
	})
	service, err := newLoginService(store, strings.Repeat("ab", 32), loginTestConfig(), time.Now, 2)
	if err != nil {
		t.Fatal(err)
	}
	service.verifyPassword = func(_, _ string) (bool, error) {
		t.Fatal("canceled lookup reached the verifier")
		return false, nil
	}

	observation := new(LoginLog)
	result, err := service.authenticate(ctx, netip.MustParseAddr("192.0.2.1"), "alice", "fixture", observation)
	if !errors.Is(err, context.Canceled) || result != (loginResult{}) ||
		!observation.RateDecision.Allowed || observation.HashOutcome != "" {
		t.Fatalf("canceled login error %v, observation %+v", err, observation)
	}
}
