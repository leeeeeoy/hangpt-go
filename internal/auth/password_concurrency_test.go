package auth

import (
	"context"
	"errors"
	"net/http"
	"net/http/httptest"
	"strings"
	"sync/atomic"
	"testing"
	"time"

	"github.com/jackc/pgx/v5"

	"github.com/hangpt/internal/db"
)

func newHashTestAPI(t *testing.T, slots, globalBurst int) *API {
	t.Helper()
	queries := db.New(testQueries{queryRow: func(_ context.Context, _ string, args ...any) pgx.Row {
		return testRow(func(dest ...any) error {
			if args[0] != "alice" {
				return pgx.ErrNoRows
			}
			*dest[0].(*int64) = 7
			*dest[1].(*string) = "stored-hash"
			return nil
		})
	}})
	config := loginTestConfig()
	config.IPBurst, config.IPTTL = 80, 3*time.Minute
	config.GlobalBurst = globalBurst
	api, err := New(queries, strings.Repeat("ab", 32), config, func() time.Time { return time.Unix(1000, 0) }, slots)
	if err != nil {
		t.Fatal(err)
	}
	return api
}

func awaitHashTest[T any](t *testing.T, ready <-chan T) T {
	t.Helper()
	select {
	case result := <-ready:
		return result
	case <-time.After(5 * time.Second):
		t.Fatal("timed out waiting for login test")
		var zero T
		return zero
	}
}

func startLogin(api *API, req *http.Request) <-chan *httptest.ResponseRecorder {
	result := make(chan *httptest.ResponseRecorder, 1)
	go func() {
		res := httptest.NewRecorder()
		api.Login(res, req)
		result <- res
	}()
	return result
}

func TestHashConcurrencyRequiresPositiveLimit(t *testing.T) {
	for _, limit := range []int{-1, 0} {
		api, err := New(nil, strings.Repeat("ab", 32), loginTestConfig(), time.Now, limit)
		if api != nil || err == nil || !strings.Contains(err.Error(), "concurrency must be positive") {
			t.Fatalf("limit %d: API present=%t, error=%v", limit, api != nil, err)
		}
	}
}

func TestHashConcurrencySharesSlotsAndWaitsForCanceledHash(t *testing.T) {
	api := newHashTestAPI(t, 2, 40)
	started := make(chan string, 2)
	release := make(chan struct{})
	var released bool
	t.Cleanup(func() {
		if !released {
			close(release)
		}
	})
	var active, calls atomic.Int32
	api.login.verifyPassword = func(password, hash string) (bool, error) {
		calls.Add(1)
		if n := active.Add(1); n > 2 {
			t.Errorf("hash concurrency = %d, exceeds two slots", n)
		}
		defer active.Add(-1)
		if password == "hold" {
			started <- hash
			<-release
		}
		return true, nil
	}

	const ip = "192.0.2.1"
	known := loginRequest(ip, "alice", "hold", nil)
	ctx, cancel := context.WithCancel(known.Context())
	defer cancel()
	first := startLogin(api, known.WithContext(ctx))
	second := startLogin(api, loginRequest(ip, "unknown", "hold", nil))
	hashes := map[string]bool{awaitHashTest(t, started): true, awaitHashTest(t, started): true}
	if len(hashes) != 2 || !hashes["stored-hash"] || !hashes[api.login.dummyHash] || active.Load() != 2 {
		t.Fatal("stored and dummy verification did not occupy the two shared slots")
	}

	cancel()
	type rejected struct {
		res <-chan *httptest.ResponseRecorder
		log *LoginLog
	}
	var attempts []rejected
	for i := range 32 {
		username := "alice"
		if i%2 == 0 {
			username = "unknown"
		}
		entry := new(LoginLog)
		attempts = append(attempts, rejected{startLogin(api, loginRequest(ip, username, "would-verify", entry)), entry})
	}
	for _, attempt := range attempts {
		res := awaitHashTest(t, attempt.res)
		if res.Code != http.StatusServiceUnavailable || res.Header().Get("Retry-After") != "" ||
			res.Header().Get("Cache-Control") != "no-store" ||
			res.Body.String() != "{\"error\":\"authentication unavailable\"}\n" ||
			attempt.log.HashOutcome != "saturated" || !attempt.log.RateDecision.Allowed {
			t.Errorf(
				"overflow: status %d, headers %v, body %q, log %+v",
				res.Code,
				res.Header(),
				res.Body.String(),
				attempt.log,
			)
		}
	}
	if calls.Load() != 2 || active.Load() != 2 {
		t.Fatalf("rejected requests changed in-flight hashes: calls %d, active %d", calls.Load(), active.Load())
	}
	close(release)
	released = true
	if res := awaitHashTest(t, first); res.Body.Len() != 0 || res.Header().Get("Content-Type") != "" {
		t.Fatal("canceled login wrote a response after hashing")
	}
	if res := awaitHashTest(t, second); res.Code != http.StatusUnauthorized ||
		res.Body.String() != "{\"error\":\"invalid credentials\"}\n" {
		t.Fatalf("dummy verification returned status %d", res.Code)
	}
	if res := awaitHashTest(
		t,
		startLogin(api, loginRequest(ip, "alice", "good", nil)),
	); res.Code != http.StatusOK ||
		calls.Load() != 3 {
		t.Fatalf("slot was not reusable: status %d, calls %d", res.Code, calls.Load())
	}
}

func TestHashConcurrencyDoesNotRefundRateTokens(t *testing.T) {
	api := newHashTestAPI(t, 1, 2)
	started := make(chan struct{})
	release := make(chan struct{})
	var released bool
	t.Cleanup(func() {
		if !released {
			close(release)
		}
	})
	var calls atomic.Int32
	api.login.verifyPassword = func(_, _ string) (bool, error) {
		if calls.Add(1) == 1 {
			close(started)
			<-release
		}
		return true, nil
	}
	const ip = "192.0.2.1"
	first := startLogin(api, loginRequest(ip, "alice", "hold", nil))
	awaitHashTest(t, started)
	saturated := new(LoginLog)
	if res := awaitHashTest(t, startLogin(api, loginRequest(ip, "bob", "overflow", saturated))); res.Code != 503 ||
		saturated.HashOutcome != "saturated" || !saturated.RateDecision.Allowed {
		t.Fatalf("overflow: status %d, log %+v", res.Code, saturated)
	}
	limited := new(LoginLog)
	if res := awaitHashTest(t, startLogin(api, loginRequest(ip, "bob", "over-rate", limited))); res.Code != 429 ||
		limited.HashOutcome != "" || limited.RateDecision.Allowed || res.Header().Get("Retry-After") != "1" {
		t.Fatalf("rate rejection: status %d, headers %v, log %+v", res.Code, res.Header(), limited)
	}
	close(release)
	released = true
	if res := awaitHashTest(t, first); res.Code != 200 {
		t.Fatalf("holder status = %d", res.Code)
	}
	if res := awaitHashTest(
		t,
		startLogin(api, loginRequest(ip, "bob", "after-release", nil)),
	); res.Code != 429 ||
		calls.Load() != 1 {
		t.Fatalf("releasing the hash slot changed the rate budget: status %d, hash calls %d", res.Code, calls.Load())
	}
}

func TestHashConcurrencyReleasesSlotAfterMismatchOrError(t *testing.T) {
	api := newHashTestAPI(t, 1, 4)
	api.login.verifyPassword = func(password, _ string) (bool, error) {
		switch password {
		case "wrong":
			return false, nil
		case "broken-hash":
			return false, errors.New("private fixture error detail")
		default:
			return true, nil
		}
	}
	for _, tc := range []struct {
		password, outcome string
		status            int
	}{
		{"wrong", "", 401},
		{"broken-hash", "error", 401},
		{"good", "", 200},
	} {
		entry := new(LoginLog)
		res := awaitHashTest(t, startLogin(api, loginRequest("192.0.2.1", "alice", tc.password, entry)))
		if res.Code != tc.status || entry.HashOutcome != tc.outcome || len(api.login.hashSlots) != 0 ||
			strings.Contains(res.Body.String(), "private fixture error detail") {
			t.Fatalf(
				"%s: status %d, outcome %q, occupied slots %d",
				tc.password,
				res.Code,
				entry.HashOutcome,
				len(api.login.hashSlots),
			)
		}
	}
}

type cancelAfterSlot struct {
	context.Context
	cancel context.CancelFunc
	checks int
}

func (ctx *cancelAfterSlot) Err() error {
	ctx.checks++
	if ctx.checks == 2 {
		ctx.cancel()
	}
	return ctx.Context.Err()
}

func TestHashConcurrencyChecksCancellationBeforeAndAfterAcquiring(t *testing.T) {
	api := newHashTestAPI(t, 1, 4)
	api.login.verifyPassword = func(_, _ string) (bool, error) {
		t.Fatal("canceled context reached hash verification")
		return false, nil
	}
	ctx, cancel := context.WithCancel(t.Context())
	cancel()
	if _, err := api.login.checkPassword(ctx, "fixture", "fixture"); !errors.Is(err, context.Canceled) ||
		len(api.login.hashSlots) != 0 {
		t.Fatalf("pre-canceled request: error %v, occupied slots %d", err, len(api.login.hashSlots))
	}
	r := loginRequest("192.0.2.1", "alice", "pre-canceled", nil)
	res := httptest.NewRecorder()
	requestCtx, cancelRequest := context.WithCancel(r.Context())
	cancelRequest()
	api.Login(res, r.WithContext(requestCtx))
	if res.Body.Len() != 0 || res.Header().Get("Content-Type") != "" {
		t.Fatal("pre-canceled login wrote an authentication response")
	}

	ctx, cancel = context.WithCancel(t.Context())
	defer cancel()
	secondCheck := &cancelAfterSlot{Context: ctx, cancel: cancel}
	if _, err := api.login.checkPassword(secondCheck, "fixture", "fixture"); !errors.Is(err, context.Canceled) ||
		secondCheck.checks != 2 || len(api.login.hashSlots) != 0 {
		t.Fatalf(
			"canceled at acquisition: error %v, checks %d, occupied slots %d",
			err,
			secondCheck.checks,
			len(api.login.hashSlots),
		)
	}
}

type blockedLoginResponse struct {
	*httptest.ResponseRecorder
	writing chan struct{}
	release chan struct{}
}

func (w blockedLoginResponse) WriteHeader(status int) {
	close(w.writing)
	<-w.release
	w.ResponseRecorder.WriteHeader(status)
}

func TestHashConcurrencyReleasesSlotBeforeWritingResponse(t *testing.T) {
	api := newHashTestAPI(t, 1, 4)
	api.login.verifyPassword = func(_, _ string) (bool, error) { return true, nil }
	writer := blockedLoginResponse{httptest.NewRecorder(), make(chan struct{}), make(chan struct{})}
	defer close(writer.release)
	const ip = "192.0.2.1"
	go api.Login(writer, loginRequest(ip, "alice", "good", nil))
	awaitHashTest(t, writer.writing)
	if res := awaitHashTest(t, startLogin(api, loginRequest(ip, "alice", "good", nil))); res.Code != http.StatusOK {
		t.Fatalf("response held a hash slot: second response status %d", res.Code)
	}
}

func TestLoginCancelsDBTimeoutBeforeHash(t *testing.T) {
	api := newHashTestAPI(t, 2, 4)
	var lookupCtx context.Context
	api.login.users = sqlcLoginUserStore{
		queries: db.New(testQueries{queryRow: func(ctx context.Context, _ string, _ ...any) pgx.Row {
			lookupCtx = ctx
			return testRow(func(...any) error { return pgx.ErrNoRows })
		}}),
	}
	api.login.verifyPassword = func(_, _ string) (bool, error) {
		if _, ok := lookupCtx.Deadline(); !ok || !errors.Is(lookupCtx.Err(), context.Canceled) {
			t.Fatal("DB timeout context was not canceled before password verification")
		}
		return false, nil
	}
	req := loginRequest("192.0.2.1", "unknown", "wrong", nil)
	res := httptest.NewRecorder()
	api.Login(res, req)
	if res.Code != 401 || req.Context().Err() != nil {
		t.Fatalf("login status %d, request context error %v", res.Code, req.Context().Err())
	}
}
