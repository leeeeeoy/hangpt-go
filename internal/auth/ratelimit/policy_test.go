package ratelimit

import (
	"fmt"
	"math"
	"net/netip"
	"sync"
	"testing"
	"time"
)

func TestLoginRatePolicyRaisesIPCostForDepletedAccount(t *testing.T) {
	start := time.Unix(100, 0)
	policy := newTestLoginRatePolicy(t, start, policyConfigForTest(
		testTrackedBucket(3, time.Second), testTrackedBucket(1, time.Minute),
		bucketConfig{10, time.Second}, 2,
	))
	ip := netip.MustParseAddr("192.0.2.1")
	otherIP := netip.MustParseAddr("192.0.2.2")

	assertLoginTake(t, policy, start, ip, "alice", true, 0)
	assertLoginTake(t, policy, start, ip, "alice", true, 0)
	assertLoginTake(t, policy, start, ip, "bob", false, time.Second)

	// Account pressure follows the account across IPs. Bob can use the
	// remaining token at the other IP because his account has its own bucket.
	assertLoginTake(t, policy, start, otherIP, "alice", true, 0)
	assertLoginTake(t, policy, start, otherIP, "bob", true, 0)
	assertLoginTake(t, policy, start, otherIP, "charlie", false, time.Second)
}

func TestLoginRatePolicyRetryAfter(t *testing.T) {
	start := time.Unix(100, 0)
	ip := netip.MustParseAddr("192.0.2.1")
	for _, tc := range []struct {
		name            string
		accountInterval time.Duration
		globalInterval  time.Duration
		username        string
		wait            time.Duration
	}{
		{"normal cost waits for IP", time.Minute, time.Second, "charlie", time.Second},
		{"normal cost waits for global", time.Minute, 3 * time.Second, "charlie", 3 * time.Second},
		{"weighted cost remains in effect", time.Minute, time.Second, "alice", 2 * time.Second},
		{"weighted cost still waits for global", time.Minute, 3 * time.Second, "alice", 3 * time.Second},
		{"account refills before weighted IP cost", 250 * time.Millisecond, time.Second, "alice", time.Second},
		{"normal IP cost refills before account", 1500 * time.Millisecond, time.Second, "alice", 1500 * time.Millisecond},
	} {
		t.Run(tc.name, func(t *testing.T) {
			policy := newTestLoginRatePolicy(t, start, policyConfigForTest(
				testTrackedBucket(2, time.Second), testTrackedBucket(1, tc.accountInterval),
				bucketConfig{2, tc.globalInterval}, 2,
			))
			assertLoginTake(t, policy, start, ip, "alice", true, 0)
			assertLoginTake(t, policy, start, ip, "bob", true, 0)
			assertLoginTake(t, policy, start, ip, tc.username, false, tc.wait)
			assertLoginTake(t, policy, start.Add(tc.wait-time.Nanosecond), ip, tc.username, false, time.Nanosecond)
			assertLoginTake(t, policy, start.Add(tc.wait), ip, tc.username, true, 0)
		})
	}
}

func TestLoginRatePolicyRejectionLeavesOtherBudgetsIntact(t *testing.T) {
	start := time.Unix(100, 0)
	ip := netip.MustParseAddr("192.0.2.1")
	otherIP := netip.MustParseAddr("192.0.2.2")
	t.Run("global rejection preserves IP and account", func(t *testing.T) {
		policy := newTestLoginRatePolicy(t, start, policyConfigForTest(
			testTrackedBucket(2, time.Hour), testTrackedBucket(1, time.Hour),
			bucketConfig{1, time.Second}, 2,
		))
		assertLoginTake(t, policy, start, ip, "alice", true, 0)
		assertLoginTake(t, policy, start, otherIP, "bob", false, time.Second)
		assertLoginTake(t, policy, start.Add(time.Second), otherIP, "bob", true, 0)
		assertLoginTake(t, policy, start.Add(2*time.Second), otherIP, "charlie", true, 0)
	})
	t.Run("IP rejection preserves global and account", func(t *testing.T) {
		policy := newTestLoginRatePolicy(t, start, policyConfigForTest(
			testTrackedBucket(2, time.Second), testTrackedBucket(1, time.Hour),
			bucketConfig{4, time.Hour}, 2,
		))
		assertLoginTake(t, policy, start, ip, "alice", true, 0)
		assertLoginTake(t, policy, start, ip, "charlie", true, 0)
		assertLoginTake(t, policy, start, ip, "bob", false, time.Second)
		assertLoginTake(t, policy, start, otherIP, "bob", true, 0)
		assertLoginTake(t, policy, start, otherIP, "dana", true, 0)
	})
	t.Run("weighted IP rejection preserves remaining IP and global tokens", func(t *testing.T) {
		policy := newTestLoginRatePolicy(t, start, policyConfigForTest(
			testTrackedBucket(2, time.Second), testTrackedBucket(1, time.Hour),
			bucketConfig{2, time.Hour}, 2,
		))
		assertLoginTake(t, policy, start, ip, "alice", true, 0)
		assertLoginTake(t, policy, start, ip, "alice", false, time.Second)
		assertLoginTake(t, policy, start, ip, "bob", true, 0)
	})
}

func TestLoginRatePolicyValidatesConfiguration(t *testing.T) {
	standard := testTrackedBucket(2, time.Second)
	global := bucketConfig{2, time.Second}
	for _, tc := range []struct {
		name   string
		config Config
	}{
		{"invalid IP capacity", policyConfigForTest(testTrackedBucket(0, time.Second), standard, global, 2)},
		{"invalid account interval", policyConfigForTest(standard, testTrackedBucket(1, -time.Second), global, 2)},
		{"overflowing global capacity", policyConfigForTest(standard, standard, bucketConfig{2, time.Duration(math.MaxInt64)}, 2)},
		{"nonpositive weighted cost", policyConfigForTest(standard, standard, global, 0)},
		{"weighted cost equals normal cost", policyConfigForTest(standard, standard, global, 1)},
		{"weighted cost exceeds IP capacity", policyConfigForTest(standard, standard, global, math.MaxInt)},
	} {
		t.Run(tc.name, func(t *testing.T) {
			if policy, err := New(
				tc.config,
				func() time.Time { return time.Unix(100, 0) },
				keepAccountKey,
			); err == nil ||
				policy != nil {
				t.Fatal("accepted invalid policy configuration")
			}
		})
	}

	// A weighted cost that spends exactly the full IP burst is valid.
	newTestLoginRatePolicy(t, time.Unix(100, 0), policyConfigForTest(standard, standard, global, 2))
}

func TestLoginRatePolicyUsesCanonicalIPAndRejectsInvalidAddresses(t *testing.T) {
	start := time.Unix(100, 0)
	policy := newTestLoginRatePolicy(t, start, policyConfigForTest(
		testTrackedBucket(2, time.Second), testTrackedBucket(1, time.Hour),
		bucketConfig{3, time.Hour}, 2,
	))
	ip := netip.MustParseAddr("192.0.2.1")
	for _, key := range []struct {
		ip       netip.Addr
		username string
	}{
		{netip.Addr{}, "alice"},
		{netip.MustParseAddr("fe80::1%eth0"), "alice"},
	} {
		if decision, err := policy.TryTake(key.ip, key.username); decision != (Decision{}) || err == nil {
			t.Fatalf("invalid key: got (%+v, %v)", decision, err)
		}
	}
	assertLoginTake(t, policy, start, ip, "alice", true, 0)
	mappedIP := netip.MustParseAddr("::ffff:192.0.2.1")
	assertLoginTake(t, policy, start, mappedIP, "bob", true, 0)
	assertLoginTake(t, policy, start, ip, "charlie", false, time.Second)
	assertLoginTake(t, policy, start, netip.MustParseAddr("2001:db8::1"), "charlie", true, 0)
}

func TestLoginRatePolicySerializesConcurrentRequests(t *testing.T) {
	const requests = 64
	start := time.Unix(100, 0)
	for _, tc := range []struct {
		name        string
		ipBurst     int
		globalBurst int
		sameIP      bool
		sameAccount bool
		wantAllowed int
	}{
		{"shared global budget", 2, 7, false, false, 7},
		{"shared IP budget", 7, requests, true, false, 7},
		{"weighted IP cost under account pressure", 7, requests, true, true, 4},
	} {
		t.Run(tc.name, func(t *testing.T) {
			policy := newTestLoginRatePolicy(t, start, policyConfigForTest(
				testTrackedBucket(tc.ipBurst, time.Second), testTrackedBucket(1, time.Second),
				bucketConfig{tc.globalBurst, time.Second}, 2,
			))
			ready := make(chan struct{})
			accepted := make(chan bool, requests)
			var workers sync.WaitGroup
			for i := range requests {
				workers.Go(func() {
					ip := netip.AddrFrom4([4]byte{192, 0, 2, byte(i + 1)})
					if tc.sameIP {
						ip = netip.AddrFrom4([4]byte{192, 0, 2, 1})
					}
					username := fmt.Sprintf("user%d", i)
					if tc.sameAccount {
						username = "alice"
					}
					<-ready
					decision, err := policy.TryTake(ip, username)
					if err != nil || decision.Allowed != (decision.RetryAfter == 0) {
						t.Errorf("unexpected decision: (%+v, %v)", decision, err)
					}
					accepted <- decision.Allowed
				})
			}
			close(ready)
			workers.Wait()
			close(accepted)
			count := 0
			for allowed := range accepted {
				if allowed {
					count++
				}
			}
			if count != tc.wantAllowed {
				t.Fatalf("admitted %d of %d concurrent requests, want %d", count, requests, tc.wantAllowed)
			}
		})
	}
}

type loginPolicyFixture struct {
	*Policy
	now time.Time
}

func testTrackedBucket(burst int, refillInterval time.Duration) trackedBucketConfig {
	return trackedBucketConfig{bucketConfig{burst, refillInterval}, 128, 24 * time.Hour}
}

func newTestLoginRatePolicy(t *testing.T, start time.Time, config Config) *loginPolicyFixture {
	t.Helper()
	fixture := &loginPolicyFixture{now: start}
	policy, err := New(config, func() time.Time { return fixture.now }, keepAccountKey)
	if err != nil {
		t.Fatal(err)
	}
	fixture.Policy = policy
	return fixture
}

func assertLoginTake(
	t *testing.T,
	policy *loginPolicyFixture,
	now time.Time,
	ip netip.Addr,
	username string,
	wantAllowed bool,
	wantWait time.Duration,
) {
	t.Helper()
	policy.now = now
	got, err := policy.TryTake(ip, username)
	if got.Allowed != wantAllowed || got.RetryAfter != wantWait || err != nil {
		t.Fatalf(
			"%s at %s from %s: got (%+v, %v), want allowed=%v retry=%s",
			username,
			now,
			ip,
			got,
			err,
			wantAllowed,
			wantWait,
		)
	}
}

func keepAccountKey(key string) (string, bool) {
	return key, true
}

func policyConfigForTest(ip, account trackedBucketConfig, global bucketConfig, weightedCost int) Config {
	return Config{
		IPBurst:               ip.burst,
		IPRefillInterval:      ip.refillInterval,
		IPMaxEntries:          ip.maxEntries,
		IPTTL:                 ip.ttl,
		AccountBurst:          account.burst,
		AccountRefillInterval: account.refillInterval,
		AccountMaxEntries:     account.maxEntries,
		AccountTTL:            account.ttl,
		GlobalBurst:           global.burst,
		GlobalRefillInterval:  global.refillInterval,
		DepletedAccountIPCost: weightedCost,
	}
}
