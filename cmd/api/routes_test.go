package main

import (
	"bytes"
	"context"
	"encoding/json"
	"errors"
	"log/slog"
	"net/http"
	"net/http/httptest"
	"net/netip"
	"slices"
	"strings"
	"testing"
	"time"

	"github.com/jackc/pgx/v5"

	"github.com/hangpt/internal/auth"
	"github.com/hangpt/internal/auth/ratelimit"
	"github.com/hangpt/internal/db"
	"github.com/hangpt/internal/requestctx"
)

type routeRow func(...any) error

func (row routeRow) Scan(dest ...any) error { return row(dest...) }

type noAccessRules struct{ pgx.Rows }

func (noAccessRules) Next() bool { return false }
func (noAccessRules) Close()     {}
func (noAccessRules) Err() error { return nil }

type routeDB struct {
	db.DBTX
	t                             *testing.T
	hash, role, ip, lookupID      string
	blocked                       bool
	healthErr, accessErr          error
	listErr, createErr, deleteErr error
	checks, logins, profiles      int
	created                       string
	deleted                       int64
	creates, deletes              int
}

func (d *routeDB) QueryRow(ctx context.Context, sql string, args ...any) pgx.Row {
	return routeRow(func(dest ...any) error {
		switch {
		case strings.HasPrefix(sql, "-- name: IsAddressBlocked "):
			d.checks++
			d.ip, d.lookupID = args[0].(string), requestctx.ID(ctx)
			*dest[0].(*bool) = d.blocked
			return d.accessErr
		case strings.HasPrefix(sql, "-- name: CheckConnection "):
			*dest[0].(*int32) = 1
			return d.healthErr
		case strings.HasPrefix(sql, "-- name: GetUserProfile "):
			d.profiles++
			*dest[0].(*int64) = 7
			*dest[1].(*string) = "alice"
			*dest[2].(*string) = d.role
		case strings.HasPrefix(sql, "-- name: GetLoginUser "):
			d.logins++
			if args[0] != "alice" {
				return pgx.ErrNoRows
			}
			*dest[0].(*int64) = 7
			*dest[1].(*string) = d.hash
		case strings.HasPrefix(sql, "-- name: CreateAccessRule "):
			d.creates++
			if d.createErr != nil {
				return d.createErr
			}
			d.created = args[0].(string)
			*dest[0].(*int64) = 9
			*dest[1].(*string) = d.created
		case strings.HasPrefix(sql, "-- name: DeleteAccessRule "):
			d.deletes++
			if d.deleteErr != nil {
				return d.deleteErr
			}
			d.deleted = args[0].(int64)
			*dest[0].(*int64) = d.deleted
		default:
			d.t.Fatalf("unexpected query %s", sql)
		}
		return nil
	})
}

func (d *routeDB) Query(_ context.Context, sql string, _ ...any) (pgx.Rows, error) {
	if !strings.HasPrefix(sql, "-- name: ListAccessRules ") {
		d.t.Fatalf("unexpected query %s", sql)
	}
	if d.listErr != nil {
		return nil, d.listErr
	}
	return noAccessRules{}, nil
}

func TestHTTPRoutesAndRequestLogging(t *testing.T) {
	const (
		proxy = "192.0.2.1"
		ip    = "198.51.100.2"
		pass  = "local password fixture"
	)
	hash, err := auth.HashPassword(pass)
	if err != nil {
		t.Fatal(err)
	}
	store := &routeDB{t: t, hash: hash, role: "USER"}
	queries := db.New(store)
	config := ratelimit.Config{
		IPBurst: 3, IPRefillInterval: 2 * time.Second, IPMaxEntries: 4, IPTTL: 6 * time.Second,
		AccountBurst: 1, AccountRefillInterval: 5 * time.Second, AccountMaxEntries: 4, AccountTTL: 10 * time.Second,
		GlobalBurst: 4, GlobalRefillInterval: time.Second, DepletedAccountIPCost: 2,
	}
	now := time.Unix(1000, 0)
	api, err := auth.New(queries, strings.Repeat("ab", 32), config, func() time.Time { return now }, 2)
	if err != nil {
		t.Fatal(err)
	}
	var logs bytes.Buffer
	handler := newHTTPHandler(
		queries,
		api,
		netip.MustParseAddr(proxy),
		"public.example.com",
		slog.New(slog.NewJSONHandler(&logs, nil)),
	)
	wantLogs := make(map[string]requestEntry)
	expectLog := func(res *httptest.ResponseRecorder, path string, status int) {
		wantLogs[res.Header().Get("X-Request-ID")] = requestEntry{Path: path, Status: status}
	}
	send := func(method, path, body, token string, viaProxy bool, headers ...string) *httptest.ResponseRecorder {
		t.Helper()
		r := httptest.NewRequestWithContext(t.Context(), method, path, strings.NewReader(body))
		r.RemoteAddr = ip + ":12345"
		if viaProxy {
			r.RemoteAddr = proxy + ":12345"
			r.Header.Set("X-Forwarded-Proto", "https")
		}
		for _, header := range headers {
			r.Header.Add("CF-Connecting-IP", header)
		}
		r.Header.Set("Content-Type", "application/json")
		r.Header.Set("X-Request-ID", "client-value")
		if token != "" {
			r.Header.Set("Authorization", "Bearer "+token)
		}
		res := httptest.NewRecorder()
		handler.ServeHTTP(res, r)
		id := res.Header().Get("X-Request-ID")
		if id == "" || id == "client-value" {
			t.Fatalf("unexpected request ID %q", id)
		}
		return res
	}

	for _, tc := range []struct {
		method, path, allow, logPath string
		status                       int
	}{
		{"GET", "/", "", "/", 200},
		{"GET", "/assets/login.js", "", "/assets/login.js", 200},
		{"GET", "/admin", "", "unmatched", 404},
		{"GET", "/admin/path-log-fixture", "", "unmatched", 404},
		{"GET", "/users/me", "", "/users/me", 401},
		{"GET", "/admin/requests", "", "/admin/requests", 401},
		{"HEAD", "/admin/requests", "", "/admin/requests", 401},
		{"GET", "/admin/access-rules", "", "/admin/access-rules", 401},
		{"POST", "/admin/access-rules", "", "/admin/access-rules", 401},
		{"DELETE", "/admin/access-rules/9", "", "/admin/access-rules/{id}", 401},
		{"POST", "/admin/requests", "GET, HEAD", "unmatched", 405},
		{"GET", "/admin/access-rules/9", "DELETE", "unmatched", 405},
		{"GET", "/admin//requests", "", "/admin/requests", http.StatusTemporaryRedirect},
	} {
		res := send(tc.method, tc.path, "", "", false, "203.0.113.50")
		if res.Code != tc.status || res.Header().Get("Allow") != tc.allow {
			t.Fatalf("%s %s: status %d, headers %v", tc.method, tc.path, res.Code, res.Header())
		}
		if store.ip != ip || store.lookupID != res.Header().Get("X-Request-ID") {
			t.Fatalf("%s %s: unexpected IP or request ID in access query", tc.method, tc.path)
		}
		expectLog(res, tc.logPath, tc.status)
	}

	redirect := httptest.NewRequestWithContext(
		t.Context(),
		http.MethodDelete,
		"http://origin-log-fixture.example/admin/access-rules/9?hidden=test",
		nil,
	)
	redirect.RemoteAddr = proxy + ":12345"
	redirect.Header.Set("X-Forwarded-Proto", "http")
	res := httptest.NewRecorder()
	checksBeforeRedirect := store.checks
	handler.ServeHTTP(res, redirect)
	if res.Code != http.StatusPermanentRedirect || store.checks != checksBeforeRedirect ||
		res.Header().Get("Location") != "https://public.example.com/admin/access-rules/9?hidden=test" {
		t.Fatalf(
			"HTTPS redirect: status %d, location %q, CIDR queries %d",
			res.Code,
			res.Header().Get("Location"),
			store.checks-checksBeforeRedirect,
		)
	}
	expectLog(res, "/admin/access-rules/{id}", http.StatusPermanentRedirect)

	logSize, accessChecks := logs.Len(), store.checks
	res = send("GET", "/healthz", "", "", true)
	if res.Code != 200 || res.Body.String() != "ok\n" ||
		res.Header().Get("Strict-Transport-Security") != "max-age=86400" ||
		logs.Len() != logSize ||
		store.checks != accessChecks {
		t.Fatalf("healthy probe: status %d, headers %v, body %q", res.Code, res.Header(), res.Body.String())
	}
	store.healthErr = errors.New("fixture")
	res = send("GET", "/healthz", "", "", false)
	if res.Code != 503 || logs.Len() <= logSize || store.checks != accessChecks {
		t.Fatalf("failed probe: status %d", res.Code)
	}
	expectLog(res, "/healthz", 503)

	const loginBody = `{"username":"ALICE","password":"` + pass + `"}`
	for _, headers := range [][]string{nil, {"invalid"}, {ip, ip}} {
		res := send("POST", "/auth/login", loginBody, "", true, headers...)
		if res.Code != 503 || store.checks != accessChecks || store.logins != 0 {
			t.Fatalf("invalid proxy header: status %d, checks %d, logins %d", res.Code, store.checks, store.logins)
		}
		expectLog(res, "/auth/login", 503)
	}
	store.blocked = true
	res = send("POST", "/auth/login", loginBody, "", true, ip)
	if res.Code != 403 || store.logins != 0 {
		t.Fatalf("blocked connection: status %d, logins %d", res.Code, store.logins)
	}
	expectLog(res, "/auth/login", 403)
	store.blocked = false
	store.accessErr = errors.New("fixture")
	res = send("POST", "/auth/login", loginBody, "", true, ip)
	if res.Code != 503 || store.logins != 0 {
		t.Fatalf("unavailable access policy: status %d, logins %d", res.Code, store.logins)
	}
	expectLog(res, "/auth/login", 503)
	store.accessErr = nil

	res = send("POST", "/auth/login", loginBody, "", true, "::ffff:"+ip)
	var login struct {
		Token string `json:"access_token"`
		Type  string `json:"token_type"`
		TTL   int    `json:"expires_in"`
	}
	if err := json.Unmarshal(res.Body.Bytes(), &login); err != nil || res.Code != 200 || login.Token == "" ||
		login.Type != "Bearer" || login.TTL != 900 || store.ip != ip {
		t.Fatalf(
			"valid login: status %d, decoded token present %t, client IP %s",
			res.Code,
			login.Token != "",
			store.ip,
		)
	}
	expectLog(res, "/auth/login", 200)
	weightedID := send("POST", "/auth/login", loginBody, "", false, "203.0.113.50").Header().Get("X-Request-ID")
	res = send("POST", "/auth/login?hidden=test", loginBody, "", true, ip)
	limitedID := res.Header().Get("X-Request-ID")
	if res.Code != 429 || res.Header().Get("Retry-After") != "4" ||
		res.Body.String() != "{\"error\":\"too many login attempts\"}\n" ||
		store.logins != 2 {
		t.Fatalf(
			"same client across trust paths: status %d, headers %v, login lookups %d",
			res.Code,
			res.Header(),
			store.logins,
		)
	}

	res = send("GET", "/users/me", "", login.Token, false)
	if res.Code != 200 ||
		res.Body.String() != "{\"id\":7,\"username\":\"alice\",\"role\":\"USER\"}\n" {
		t.Fatalf("user profile: status %d, body %s", res.Code, res.Body.String())
	}
	expectLog(res, "/users/me", 200)
	res = send("DELETE", "/admin/access-rules/%39", "", login.Token, false)
	if res.Code != 403 || store.deleted != 0 {
		t.Fatalf("regular user deletion: status %d, deleted %d", res.Code, store.deleted)
	}
	expectLog(res, "/admin/access-rules/{id}", 403)
	store.role = "ADMIN"
	if res := send("GET", "/admin/access-rules", "", login.Token, true, "2001:db8::7"); res.Code != 200 ||
		res.Body.String() != "{\"client_ip\":\"2001:db8::7\",\"rules\":[]}\n" || store.ip != "2001:db8::7" {
		t.Fatalf("list access rules: status %d, body %s, IP %s", res.Code, res.Body.String(), store.ip)
	}
	if res := send(
		"POST",
		"/admin/access-rules",
		`{"cidr":"198.51.100.0/24"}`,
		login.Token,
		true,
		"::ffff:"+ip,
	); res.Code != 422 ||
		store.created != "" {
		t.Fatalf("self block: status %d, created %q", res.Code, store.created)
	}
	res = send("POST", "/admin/access-rules", `{"cidr":"203.0.113.9/24"}`, login.Token, false)
	createdID := res.Header().Get("X-Request-ID")
	if res.Code != 201 ||
		store.created != "203.0.113.0/24" {
		t.Fatalf("create rule: status %d, CIDR %q", res.Code, store.created)
	}
	expectLog(res, "/admin/access-rules", 201)
	res = send("DELETE", "/admin/access-rules/%39", "", login.Token, false)
	deletedID := res.Header().Get("X-Request-ID")
	if res.Code != 204 || store.deleted != 9 {
		t.Fatalf("delete rule: status %d, deleted %d", res.Code, store.deleted)
	}
	res = send("GET", "/admin/requests", "", login.Token, false)
	var recent []requestEntry
	if err := json.Unmarshal(res.Body.Bytes(), &recent); err != nil || res.Code != 200 || len(recent) == 0 ||
		recent[0].Path != "/admin/access-rules/{id}" || recent[0].ID != deletedID || store.profiles != 7 {
		t.Fatalf(
			"recent request contract: status %d, entries %d, profile lookups %d",
			res.Code,
			len(recent),
			store.profiles,
		)
	}
	store.role = "USER"
	res = send("GET", "/admin/requests", "", login.Token, false)
	if res.Code != 403 || store.profiles != 8 {
		t.Fatalf("revoked administrator role: status %d, lookups %d", res.Code, store.profiles)
	}
	expectLog(res, "/admin/requests", 403)

	// An invalid stored hash still returns the generic login error. Only the
	// fixed outcome goes to the request log.
	now = now.Add(10 * time.Second)
	store.hash = "private-hash-log-fixture"
	logSize = logs.Len()
	res = send("POST", "/auth/login", loginBody, "", false)
	var hashFailure struct {
		ID      string `json:"request_id"`
		Outcome string `json:"login_hash_outcome"`
	}
	if err := json.Unmarshal(logs.Bytes()[logSize:], &hashFailure); err != nil {
		t.Fatal(err)
	}
	if res.Code != 401 || res.Body.String() != "{\"error\":\"invalid credentials\"}\n" ||
		hashFailure.Outcome != "error" || hashFailure.ID != res.Header().Get("X-Request-ID") {
		t.Fatalf("stored hash failure: status %d, outcome %q", res.Code, hashFailure.Outcome)
	}

	if strings.Contains(logs.String(), pass) || strings.Contains(logs.String(), login.Token) ||
		strings.Contains(logs.String(), "hidden=test") || strings.Contains(logs.String(), "client-value") ||
		strings.Contains(logs.String(), "path-log-fixture") || strings.Contains(logs.String(), "origin-log-fixture") ||
		strings.Contains(logs.String(), store.hash) {
		t.Fatal("request data leaked into logs")
	}
	verifyRouteLogs(t, logs.Bytes(), wantLogs, weightedID, limitedID, createdID, deletedID)

	// Check failure responses separately from the successful audit events above.
	t.Run("rule failures do not log success", func(t *testing.T) {
		cid := `{"cidr":"203.0.113.9/24"}`
		res := send("POST", "/admin/access-rules", cid, "", false)
		if res.Code != 401 || res.Body.String() != "{\"error\":\"authentication required\"}\n" ||
			res.Header().Get("WWW-Authenticate") != "Bearer" {
			t.Fatalf("unauthenticated rule creation: status %d, body %q", res.Code, res.Body.String())
		}
		res = send("POST", "/admin/access-rules", cid, login.Token, false)
		if res.Code != 403 || res.Body.String() != "{\"error\":\"administrator access required\"}\n" ||
			store.creates != 1 || store.deletes != 1 {
			t.Fatalf(
				"unauthorized modification: status %d, creates %d, deletes %d",
				res.Code,
				store.creates,
				store.deletes,
			)
		}
		store.role = "ADMIN"
		failure := errors.New("fixture storage outage")
		for _, tc := range []struct {
			method, path, body, message string
			storeErr                    error
			status                      int
		}{
			{"POST", "/admin/access-rules", `{"cidr":"bad"}`, "valid IPv4 or IPv6 CIDR required", nil, 400},
			{"DELETE", "/admin/access-rules/0", "", "invalid access rule ID", nil, 400},
			{"POST", "/admin/access-rules", cid, "access rule already exists", pgx.ErrNoRows, 409},
			{"DELETE", "/admin/access-rules/9", "", "access rule not found", pgx.ErrNoRows, 404},
			{"GET", "/admin/access-rules", "", "access rules unavailable", failure, 503},
			{"POST", "/admin/access-rules", cid, "access rules unavailable", failure, 503},
			{"DELETE", "/admin/access-rules/9", "", "access rules unavailable", failure, 503},
		} {
			store.listErr, store.createErr, store.deleteErr = tc.storeErr, tc.storeErr, tc.storeErr
			logStart := logs.Len()
			res := send(tc.method, tc.path, tc.body, login.Token, false)
			if res.Code != tc.status || res.Body.String() != tc.message+"\n" ||
				res.Header().Get("Content-Type") != "text/plain; charset=utf-8" ||
				res.Header().Get("Cache-Control") != "no-store" {
				t.Fatalf(
					"%s %s: status %d, body %q, headers %v",
					tc.method,
					tc.path,
					res.Code,
					res.Body.String(),
					res.Header(),
				)
			}
			if output := logs.String()[logStart:]; strings.Contains(output, "access rule created") ||
				strings.Contains(output, "access rule deleted") || strings.Contains(output, failure.Error()) {
				t.Fatalf("unexpected audit or storage details for %s %s", tc.method, tc.path)
			}
		}
		if store.creates != 3 || store.deletes != 3 {
			t.Fatalf("failed input unexpectedly reached storage: creates %d, deletes %d", store.creates, store.deletes)
		}
	})
}

func verifyRouteLogs(
	t *testing.T,
	logs []byte,
	wantLogs map[string]requestEntry,
	weightedID, limitedID, createdID, deletedID string,
) {
	t.Helper()
	found := make(map[string]bool)
	for _, line := range bytes.Split(bytes.TrimSpace(logs), []byte{'\n'}) {
		var entry struct {
			Message string   `json:"msg"`
			ID      string   `json:"request_id"`
			Path    string   `json:"path"`
			Status  int      `json:"status"`
			Outcome string   `json:"login_rate_outcome"`
			Reasons []string `json:"login_rate_reasons"`
			ActorID int64    `json:"actor_id"`
			RuleID  int64    `json:"rule_id"`
		}
		if err := json.Unmarshal(line, &entry); err != nil {
			t.Fatal(err)
		}
		if want, ok := wantLogs[entry.ID]; ok && entry.Message == "http request" {
			if entry.Path != want.Path || entry.Status != want.Status {
				t.Errorf(
					"request %s: logged %s (%d), want %s (%d)",
					entry.ID,
					entry.Path,
					entry.Status,
					want.Path,
					want.Status,
				)
			}
			delete(wantLogs, entry.ID)
		}
		switch entry.ID {
		case weightedID:
			found["weighted"] = entry.Path == "/auth/login" && entry.Status == 200 && entry.Outcome == "weighted" &&
				slices.Equal(entry.Reasons, []string{"account_depleted"})
		case limitedID:
			found["limited"] = entry.Path == "/auth/login" && entry.Status == 429 && entry.Outcome == "limited" &&
				slices.Equal(entry.Reasons, []string{"ip_budget", "account_depleted"})
		case createdID:
			if entry.Message == "access rule created" {
				found["create audit"] = entry.ActorID == 7 && entry.RuleID == 9
			}
		case deletedID:
			if entry.Message == "access rule deleted" {
				found["delete audit"] = entry.ActorID == 7 && entry.RuleID == 9
			} else {
				found["route"] = entry.Path == "/admin/access-rules/{id}" && entry.Status == 204
			}
		}
	}
	for id, want := range wantLogs {
		t.Errorf("missing HTTP log for %s (%d), request %s", want.Path, want.Status, id)
	}
	for _, check := range []string{"weighted", "limited", "create audit", "delete audit", "route"} {
		if !found[check] {
			t.Errorf("missing or invalid %s log", check)
		}
	}
}
