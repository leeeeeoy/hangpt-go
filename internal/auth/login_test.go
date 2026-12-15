package auth

import (
	"context"
	"encoding/json"
	"net/http"
	"net/http/httptest"
	"net/netip"
	"strings"
	"sync"
	"sync/atomic"
	"testing"
	"time"

	"github.com/jackc/pgx/v5"

	"github.com/hangpt/internal/auth/ratelimit"
	"github.com/hangpt/internal/db"
	"github.com/hangpt/internal/requestctx"
)

type testQueries struct {
	db.DBTX
	queryRow func(context.Context, string, ...any) pgx.Row
}

func (q testQueries) QueryRow(ctx context.Context, sql string, args ...any) pgx.Row {
	return q.queryRow(ctx, sql, args...)
}

type testRow func(...any) error

func (row testRow) Scan(dest ...any) error { return row(dest...) }

func loginTestConfig() ratelimit.Config {
	return ratelimit.Config{
		IPBurst: 3, IPRefillInterval: 2 * time.Second, IPMaxEntries: 4, IPTTL: 6 * time.Second,
		AccountBurst: 1, AccountRefillInterval: 5 * time.Second, AccountMaxEntries: 4, AccountTTL: 10 * time.Second,
		GlobalBurst: 4, GlobalRefillInterval: time.Second, DepletedAccountIPCost: 2,
	}
}

func newTestAPI(t *testing.T, queries *db.Queries, config ratelimit.Config, clock func() time.Time) *API {
	t.Helper()
	api, err := New(queries, strings.Repeat("ab", 32), config, clock, config.GlobalBurst)
	if err != nil {
		t.Fatal(err)
	}
	return api
}

func TestNewRejectsInvalidLoginPolicy(t *testing.T) {
	cfg := loginTestConfig()
	cfg.IPTTL = time.Second
	api, err := New(nil, strings.Repeat("ab", 32), cfg, time.Now, 2)
	if api != nil || err == nil || !strings.Contains(err.Error(), "IP budget: TTL") {
		t.Fatalf("invalid login policy returned API=%t, error=%v", api != nil, err)
	}
}

func loginRequest(ip, username, password string, result *LoginLog) *http.Request {
	//nolint:errcheck // A map containing only strings is always encodable.
	body, _ := json.Marshal(map[string]string{"username": username, "password": password})
	ctx := context.Background()
	if ip != "" {
		ctx = requestctx.WithClientIP(ctx, netip.MustParseAddr(ip))
	}
	if result != nil {
		ctx = WithLoginLog(ctx, result)
	}
	r := httptest.NewRequestWithContext(ctx, http.MethodPost, "/auth/login", strings.NewReader(string(body)))
	r.Header.Set("Content-Type", "application/json; charset=utf-8")
	return r
}

func TestLoginRatePolicyOverHTTP(t *testing.T) {
	const a, b, c = "192.0.2.1", "192.0.2.2", "2001:db8::3"
	const ip, global = ratelimit.ReasonIP, ratelimit.ReasonGlobal
	const account, ipCap, accountCap = ratelimit.ReasonAccountDepleted, ratelimit.ReasonIPCapacity, ratelimit.ReasonAccountCapacity
	type attempt struct {
		at       time.Duration
		ip, name string
		retry    string
		reasons  ratelimit.Reason
	}
	for _, scenario := range []struct {
		name   string
		config func(*ratelimit.Config)
		steps  []attempt
	}{
		{"same IP across accounts", nil, []attempt{
			{0, a, "alice", "", 0}, {0, a, "bob", "", 0}, {0, a, "carol", "", 0},
			{0, a, "dave", "2", ip}, {0, b, "dave", "", 0},
		}},
		{"multiple IPs share normalized account", nil, []attempt{
			{0, a, "alice", "", 0}, {0, b, "ALICE", "", account}, {0, b, "bob", "", 0},
			{0, b, "carol", "2", ip}, {0, c, "Alice", "", account},
		}},
		{"weighted path can recover before account refills", nil, []attempt{
			{0, a, "alice", "", 0}, {0, a, "alice", "", account},
			{0, a, "alice", "4", ip | account},
			{3500 * time.Millisecond, a, "alice", "1", ip | account},
			{4 * time.Second, a, "alice", "", account},
		}},
		{"account recoverable before weighted IP", func(c *ratelimit.Config) {
			c.AccountRefillInterval = 2500 * time.Millisecond
		}, []attempt{
			{0, a, "alice", "", 0}, {0, a, "alice", "", account},
			{0, a, "alice", "3", ip | account},
			{500 * time.Millisecond, a, "alice", "2", ip | account},
			{2499 * time.Millisecond, a, "alice", "1", ip | account},
			{2500 * time.Millisecond, a, "alice", "", 0},
		}},
		{"global and IP rejections do not spend other budgets", func(c *ratelimit.Config) {
			c.GlobalBurst = 1
			c.IPBurst = 2
		}, []attempt{
			{0, a, "alice", "", 0}, {0, b, "bob", "1", global},
			{time.Second, b, "alice", "", account},
			{2 * time.Second, b, "bob", "1", ip},
			{2 * time.Second, c, "bob", "", 0},
		}},
		{"IP capacity protects tracked IP", func(c *ratelimit.Config) { c.IPMaxEntries = 1 }, []attempt{
			{0, a, "alice", "", 0}, {0, b, "bob", "6", ipCap}, {0, a, "bob", "", 0},
			{6 * time.Second, b, "carol", "", 0},
		}},
		{"account capacity uses weighted path", func(c *ratelimit.Config) { c.AccountMaxEntries = 1 }, []attempt{
			{0, a, "alice", "", 0}, {0, a, "bob", "", accountCap}, {0, a, "carol", "4", ip | accountCap},
			{0, c, "bob", "", accountCap}, {10 * time.Second, a, "bob", "", 0},
		}},
	} {
		t.Run(scenario.name, func(t *testing.T) {
			var lookups, hashes int
			q := db.New(testQueries{queryRow: func(_ context.Context, _ string, _ ...any) pgx.Row {
				lookups++
				return testRow(func(...any) error { return pgx.ErrNoRows })
			}})
			start := time.Unix(1000, 0)
			now := start
			config := loginTestConfig()
			if scenario.config != nil {
				scenario.config(&config)
			}
			api := newTestAPI(t, q, config, func() time.Time { return now })
			api.login.verifyPassword = func(_, _ string) (bool, error) { hashes++; return false, nil }

			admitted := 0
			for i, step := range scenario.steps {
				now = start.Add(step.at)
				res := httptest.NewRecorder()
				var entry LoginLog
				api.Login(res, loginRequest(step.ip, step.name, "test-password", &entry))
				decision := entry.RateDecision
				status, body := http.StatusUnauthorized, "{\"error\":\"invalid credentials\"}\n"
				if step.retry != "" {
					status, body = http.StatusTooManyRequests, "{\"error\":\"too many login attempts\"}\n"
				} else {
					admitted++
				}
				if res.Code != status || res.Header().Get("Retry-After") != step.retry || res.Body.String() != body ||
					res.Header().Get("Cache-Control") != "no-store" ||
					res.Header().Get("Content-Type") != "application/json" {
					t.Fatalf("step %d: status %d, headers %v, body %s", i, res.Code, res.Header(), res.Body.String())
				}
				if decision.Allowed != (step.retry == "") || decision.Reasons != step.reasons {
					t.Fatalf("step %d: decision %+v, want reasons %d", i, decision, step.reasons)
				}
				if lookups != admitted || hashes != admitted {
					t.Fatalf("step %d: lookups %d, hashes %d, admitted %d", i, lookups, hashes, admitted)
				}
			}
		})
	}
}

func TestLoginRatePolicyConcurrentHTTPRequests(t *testing.T) {
	var lookups, hashes, admitted, rejected atomic.Int32
	q := db.New(testQueries{queryRow: func(_ context.Context, _ string, _ ...any) pgx.Row {
		lookups.Add(1)
		return testRow(func(...any) error { return pgx.ErrNoRows })
	}})
	api := newTestAPI(t, q, loginTestConfig(), func() time.Time { return time.Unix(1000, 0) })
	api.login.verifyPassword = func(_, _ string) (bool, error) { hashes.Add(1); return false, nil }
	var wg sync.WaitGroup
	start := make(chan struct{})
	for i := range 32 {
		wg.Go(func() {
			<-start
			addr := netip.AddrFrom4([4]byte{192, 0, 2, byte(i + 1)})
			res := httptest.NewRecorder()
			api.Login(res, loginRequest(addr.String(), "alice", "test-password", nil))
			switch res.Code {
			case http.StatusUnauthorized:
				admitted.Add(1)
			case http.StatusTooManyRequests:
				rejected.Add(1)
			default:
				t.Errorf("unexpected HTTP status %d", res.Code)
			}
		})
	}
	close(start)
	wg.Wait()
	if admitted.Load() != 4 || rejected.Load() != 28 || lookups.Load() != 4 || hashes.Load() != 4 {
		t.Fatalf(
			"admitted=%d rejected=%d lookups=%d hashes=%d",
			admitted.Load(),
			rejected.Load(),
			lookups.Load(),
			hashes.Load(),
		)
	}
}

func TestLoginInputFailuresDoNotSpendBudget(t *testing.T) {
	lookups := 0
	q := db.New(testQueries{queryRow: func(_ context.Context, _ string, args ...any) pgx.Row {
		lookups++
		if args[0] != "alice" {
			t.Fatalf("login lookup argument = %q", args[0])
		}
		return testRow(func(...any) error { return pgx.ErrNoRows })
	}})
	cfg := loginTestConfig()
	cfg.GlobalBurst = 1
	api := newTestAPI(t, q, cfg, func() time.Time { return time.Unix(1000, 0) })
	api.login.verifyPassword = func(_, _ string) (bool, error) { return false, nil }

	for _, tc := range []struct {
		name, body, contentType, ip string
		status                      int
	}{
		{"wrong content type", "{}", "text/plain", "192.0.2.1", 415},
		{"unknown field", `{"username":"alice","password":"pass","role":"ADMIN"}`, "application/json", "192.0.2.1", 400},
		{"extra JSON", "{} {}", "application/json", "192.0.2.1", 400},
		{"body too large", "{}" + strings.Repeat(" ", 8*1024), "application/json", "192.0.2.1", 400},
		{"invalid username", `{"username":" alice","password":"pass"}`, "application/json", "192.0.2.1", 401},
		{"empty password", `{"username":"alice","password":""}`, "application/json", "192.0.2.1", 401},
		{"password too large", `{"username":"alice","password":"` + strings.Repeat("a", MaxPasswordBytes+1) + `"}`, "application/json", "192.0.2.1", 401},
		{"missing validated IP", `{"username":"alice","password":"pass"}`, "application/json", "", 503},
		{"invalid credentials before missing IP", `{"username":"alice","password":""}`, "application/json", "", 401},
	} {
		t.Run(tc.name, func(t *testing.T) {
			req := httptest.NewRequestWithContext(
				t.Context(),
				http.MethodPost,
				"/auth/login",
				strings.NewReader(tc.body),
			)
			req.Header.Set("Content-Type", tc.contentType)
			if tc.ip != "" {
				req = req.WithContext(requestctx.WithClientIP(req.Context(), netip.MustParseAddr(tc.ip)))
			}
			res := httptest.NewRecorder()
			api.Login(res, req)
			if res.Code != tc.status || res.Header().Get("Retry-After") != "" || lookups != 0 {
				t.Fatalf("status %d, headers %v, lookups %d", res.Code, res.Header(), lookups)
			}
			if tc.status == http.StatusUnauthorized && (res.Header().Get("WWW-Authenticate") != "" ||
				res.Header().Get("Cache-Control") != "no-store" ||
				res.Body.String() != "{\"error\":\"invalid credentials\"}\n") {
				t.Fatalf("login 401 headers %v, body %q", res.Header(), res.Body.String())
			}
		})
	}
	// The only token is still available after all the invalid attempts.
	res := httptest.NewRecorder()
	api.Login(res, loginRequest("192.0.2.1", "ALICE", "test-password", nil))
	if res.Code != http.StatusUnauthorized || lookups != 1 {
		t.Fatalf("valid input was not evaluated: status %d, lookups %d", res.Code, lookups)
	}
}

func TestLoginCanceledBeforePolicyKeepsBudget(t *testing.T) {
	var lookups, hashes int
	queries := db.New(testQueries{queryRow: func(context.Context, string, ...any) pgx.Row {
		lookups++
		return testRow(func(...any) error { return pgx.ErrNoRows })
	}})
	config := loginTestConfig()
	config.GlobalBurst = 1
	api := newTestAPI(t, queries, config, func() time.Time { return time.Unix(1000, 0) })
	api.login.verifyPassword = func(_, _ string) (bool, error) {
		hashes++
		return false, nil
	}

	req := loginRequest("192.0.2.1", "alice", "test-password", nil)
	ctx, cancel := context.WithCancel(req.Context())
	cancel()
	res := httptest.NewRecorder()
	api.Login(res, req.WithContext(ctx))
	if lookups != 0 || hashes != 0 || res.Body.Len() != 0 {
		t.Fatalf("canceled request: %d lookups, %d hashes, body %q", lookups, hashes, res.Body.String())
	}

	entry := new(LoginLog)
	res = httptest.NewRecorder()
	api.Login(res, loginRequest("192.0.2.1", "alice", "test-password", entry))
	if res.Code != http.StatusUnauthorized || lookups != 1 || hashes != 1 || !entry.RateDecision.Allowed ||
		entry.RateDecision.Reasons != 0 {
		t.Fatalf(
			"next login: status %d, %d lookups, %d hashes, decision %+v",
			res.Code,
			lookups,
			hashes,
			entry.RateDecision,
		)
	}
}

func TestLoginCanceledDuringPolicySkipsLookupWithoutRefund(t *testing.T) {
	queries := db.New(testQueries{queryRow: func(context.Context, string, ...any) pgx.Row {
		t.Fatal("canceled request reached the login user query")
		return nil
	}})
	config := loginTestConfig()
	config.GlobalBurst = 1
	var cancelDuringPolicy context.CancelFunc
	api := newTestAPI(t, queries, config, func() time.Time {
		if cancelDuringPolicy != nil {
			cancelDuringPolicy()
		}
		return time.Unix(1000, 0)
	})
	api.login.verifyPassword = func(_, _ string) (bool, error) {
		t.Fatal("canceled request reached the hash verifier")
		return false, nil
	}

	req := loginRequest("192.0.2.1", "alice", "test-password", nil)
	ctx, cancel := context.WithCancel(req.Context())
	defer cancel()
	cancelDuringPolicy = cancel
	res := httptest.NewRecorder()
	api.Login(res, req.WithContext(ctx))
	if ctx.Err() != context.Canceled || res.Body.Len() != 0 {
		t.Fatalf("canceled request: context %v, body %q", ctx.Err(), res.Body.String())
	}
	cancelDuringPolicy = nil

	res = httptest.NewRecorder()
	api.Login(res, loginRequest("192.0.2.1", "alice", "test-password", nil))
	if res.Code != http.StatusTooManyRequests || res.Header().Get("Retry-After") != "1" {
		t.Fatalf("expected the spent budget to remain spent: status %d, headers %v", res.Code, res.Header())
	}
}

func TestLoginDeadlineResponses(t *testing.T) {
	lookupCalls := 0
	var canceledLookup context.Context
	queries := db.New(testQueries{queryRow: func(ctx context.Context, _ string, _ ...any) pgx.Row {
		lookupCalls++
		canceledLookup = ctx
		return testRow(func(...any) error { return context.DeadlineExceeded })
	}})
	api := newTestAPI(t, queries, loginTestConfig(), time.Now)
	api.login.verifyPassword = func(_, _ string) (bool, error) {
		t.Error("deadline failure reached the hash verifier")
		return false, nil
	}

	req := loginRequest("192.0.2.1", "alice", "test-password", nil)
	expired, cancel := context.WithDeadline(req.Context(), time.Unix(1, 0))
	defer cancel()
	res := httptest.NewRecorder()
	api.Login(res, req.WithContext(expired))
	if res.Code != http.StatusServiceUnavailable ||
		res.Body.String() != "{\"error\":\"request deadline exceeded\"}\n" ||
		res.Header().Get("Cache-Control") != "no-store" ||
		lookupCalls != 0 {
		t.Errorf(
			"request deadline: status %d, calls %d, headers %v, body %q",
			res.Code,
			lookupCalls,
			res.Header(),
			res.Body.String(),
		)
	}

	res = httptest.NewRecorder()
	api.Login(res, loginRequest("192.0.2.1", "alice", "test-password", nil))
	if res.Code != http.StatusServiceUnavailable ||
		res.Body.String() != "{\"error\":\"authentication unavailable\"}\n" ||
		lookupCalls != 1 ||
		canceledLookup == nil ||
		canceledLookup.Err() != context.Canceled {
		t.Errorf("DB deadline: status %d, calls %d, body %q", res.Code, lookupCalls, res.Body.String())
	}
}

func TestLoginPolicyErrorStopsAuthentication(t *testing.T) {
	queries := db.New(testQueries{queryRow: func(context.Context, string, ...any) pgx.Row {
		t.Fatal("policy error reached the login user query")
		return nil
	}})
	config := loginTestConfig()
	api := newTestAPI(t, queries, config, time.Now)
	api.login.verifyPassword = func(_, _ string) (bool, error) {
		t.Fatal("policy error reached password verification")
		return false, nil
	}
	// Make the policy reject a username that passes HTTP input validation.
	policy, err := ratelimit.New(config, time.Now, func(string) (string, bool) { return "", false })
	if err != nil {
		t.Fatal(err)
	}
	api.login.loginLimit = policy

	res := httptest.NewRecorder()
	api.Login(res, loginRequest("192.0.2.1", "alice", "test-password", nil))
	if res.Code != http.StatusServiceUnavailable || res.Header().Get("Retry-After") != "" ||
		res.Body.String() != "{\"error\":\"authentication unavailable\"}\n" {
		t.Fatalf("policy error: status %d, headers %v, body %q", res.Code, res.Header(), res.Body.String())
	}
}

func TestLoginUnknownAccountAndWrongPassword(t *testing.T) {
	q := db.New(testQueries{queryRow: func(_ context.Context, _ string, args ...any) pgx.Row {
		return testRow(func(dest ...any) error {
			if args[0] != "alice" {
				return pgx.ErrNoRows
			}
			*dest[0].(*int64) = 1
			*dest[1].(*string) = "stored-hash"
			return nil
		})
	}})
	api := newTestAPI(t, q, loginTestConfig(), time.Now)
	var verified []string
	api.login.verifyPassword = func(_, hash string) (bool, error) {
		verified = append(verified, hash)
		return false, nil
	}
	for _, username := range []string{"alice", "unknown"} {
		res := httptest.NewRecorder()
		api.Login(res, loginRequest("192.0.2.1", username, "wrong-password", nil))
		if res.Code != http.StatusUnauthorized || res.Body.String() != "{\"error\":\"invalid credentials\"}\n" {
			t.Fatalf("%s: status %d, body %s", username, res.Code, res.Body.String())
		}
	}
	if len(verified) != 2 || verified[0] != "stored-hash" || verified[1] != api.login.dummyHash {
		t.Fatalf("wrong password paths: %d verifications", len(verified))
	}
}
