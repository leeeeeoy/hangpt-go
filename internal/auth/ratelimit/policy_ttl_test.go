package ratelimit

import (
	"fmt"
	"net/netip"
	"strings"
	"sync"
	"testing"
	"time"
)

func TestLoginRatePolicyIPCapacityExpiresAtLastCharge(t *testing.T) {
	start := time.Unix(100, 0)
	policy := newTestLoginRatePolicy(t, start, policyConfigForTest(
		trackedBucketConfig{bucketConfig{2, time.Second}, 1, 5 * time.Second},
		trackedBucketConfig{bucketConfig{1, time.Second}, 4, 5 * time.Second},
		bucketConfig{10, time.Second},
		2,
	))

	activeIP := netip.MustParseAddr("192.0.2.1")
	newIP := netip.MustParseAddr("192.0.2.2")
	assertLoginDecision(t, policy, start, activeIP, "alice", Decision{Allowed: true})
	assertLoginDecision(
		t, policy, start.Add(2*time.Second), newIP, "bob",
		Decision{RetryAfter: 3 * time.Second, Reasons: ReasonIPCapacity},
	)
	assertLoginDecision(t, policy, start.Add(3*time.Second), activeIP, "charlie", Decision{Allowed: true})
	assertLoginDecision(
		t, policy, start.Add(5*time.Second), newIP, "bob",
		Decision{RetryAfter: 3 * time.Second, Reasons: ReasonIPCapacity},
	)
	assertLoginDecision(
		t, policy, start.Add(8*time.Second-time.Nanosecond), newIP, "bob",
		Decision{RetryAfter: time.Nanosecond, Reasons: ReasonIPCapacity},
	)
	assertLoginDecision(t, policy, start.Add(8*time.Second), newIP, "bob", Decision{Allowed: true})
}

func TestLoginRatePolicyDebitingOldestMovesItsExpiryBehindOtherEntries(t *testing.T) {
	start := time.Unix(100, 0)
	policy := newTestLoginRatePolicy(t, start, policyConfigForTest(
		trackedBucketConfig{bucketConfig{2, time.Second}, 2, 5 * time.Second},
		testTrackedBucket(1, time.Second),
		bucketConfig{10, time.Second},
		2,
	))
	firstIP := netip.MustParseAddr("192.0.2.1")
	secondIP := netip.MustParseAddr("192.0.2.2")
	newIP := netip.MustParseAddr("192.0.2.3")
	assertLoginDecision(t, policy, start, firstIP, "alice", Decision{Allowed: true})
	assertLoginDecision(t, policy, start.Add(time.Second), secondIP, "bob", Decision{Allowed: true})
	assertLoginDecision(t, policy, start.Add(2*time.Second), firstIP, "dana", Decision{Allowed: true})
	assertLoginDecision(t, policy, start.Add(5*time.Second), newIP, "charlie", Decision{
		RetryAfter: time.Second, Reasons: ReasonIPCapacity,
	})
	assertLoginDecision(t, policy, start.Add(6*time.Second), newIP, "charlie", Decision{Allowed: true})
	assertLoginDecision(t, policy, start.Add(6*time.Second), secondIP, "bob", Decision{
		RetryAfter: time.Second, Reasons: ReasonIPCapacity,
	})
}

func TestLoginRatePolicyAccountCapacityUsesWeightedPath(t *testing.T) {
	start := time.Unix(100, 0)
	policy := newTestLoginRatePolicy(t, start, policyConfigForTest(
		trackedBucketConfig{bucketConfig{2, 4 * time.Second}, 3, 8 * time.Second},
		trackedBucketConfig{bucketConfig{1, time.Second}, 1, 3 * time.Second},
		bucketConfig{10, time.Second},
		2,
	))
	ip := netip.MustParseAddr("192.0.2.1")
	fallbackIP := netip.MustParseAddr("192.0.2.2")

	assertLoginDecision(t, policy, start, ip, "alice", Decision{Allowed: true})
	assertLoginDecision(t, policy, start, fallbackIP, "bob", Decision{
		Allowed: true, Reasons: ReasonAccountCapacity,
	})
	assertLoginDecision(t, policy, start, fallbackIP, "bob", Decision{
		RetryAfter: 4 * time.Second, Reasons: ReasonAccountCapacity | ReasonIP,
	})
	assertLoginDecision(t, policy, start.Add(2*time.Second), fallbackIP, "bob", Decision{
		RetryAfter: 2 * time.Second, Reasons: ReasonAccountCapacity | ReasonIP,
	})
	assertLoginDecision(t, policy, start.Add(3*time.Second), fallbackIP, "bob", Decision{
		RetryAfter: time.Second, Reasons: ReasonIP,
	})
	assertLoginDecision(t, policy, start.Add(4*time.Second), fallbackIP, "bob", Decision{Allowed: true})
}

func TestLoginRatePolicyWeightedDebitDoesNotRenewAccount(t *testing.T) {
	start := time.Unix(100, 0)
	policy := newTestLoginRatePolicy(t, start, policyConfigForTest(
		trackedBucketConfig{bucketConfig{2, time.Second}, 3, 2 * time.Second},
		trackedBucketConfig{bucketConfig{1, 4 * time.Second}, 1, 4 * time.Second},
		bucketConfig{10, time.Second},
		2,
	))
	ip := netip.MustParseAddr("192.0.2.1")
	fallbackIP := netip.MustParseAddr("192.0.2.2")
	assertLoginDecision(t, policy, start, ip, "alice", Decision{Allowed: true})
	assertLoginDecision(t, policy, start.Add(time.Second), fallbackIP, "alice", Decision{
		Allowed: true, Reasons: ReasonAccountDepleted,
	})
	assertLoginDecision(t, policy, start.Add(4*time.Second), fallbackIP, "bob", Decision{Allowed: true})
}

func TestLoginRatePolicyRejectionDoesNotRenewOrReserveSlots(t *testing.T) {
	start := time.Unix(100, 0)
	policy := newTestLoginRatePolicy(t, start, policyConfigForTest(
		trackedBucketConfig{bucketConfig{3, 500 * time.Millisecond}, 1, 2 * time.Second},
		trackedBucketConfig{bucketConfig{1, time.Second}, 1, 2 * time.Second},
		bucketConfig{2, 10 * time.Second},
		2,
	))
	ip := netip.MustParseAddr("192.0.2.1")
	bobIP := netip.MustParseAddr("192.0.2.2")
	charlieIP := netip.MustParseAddr("192.0.2.3")
	assertLoginDecision(t, policy, start, ip, "alice", Decision{Allowed: true})
	assertLoginDecision(t, policy, start, ip, "alice", Decision{Allowed: true, Reasons: ReasonAccountDepleted})

	// Both keyed budgets can pay a normal request, but the global budget
	// cannot. Rejecting it must preserve both expiration deadlines.
	assertLoginDecision(t, policy, start.Add(time.Second), ip, "alice", Decision{
		RetryAfter: 9 * time.Second, Reasons: ReasonGlobal,
	})
	assertLoginDecision(t, policy, start.Add(time.Second), bobIP, "bob", Decision{
		RetryAfter: 9 * time.Second, Reasons: ReasonIPCapacity | ReasonGlobal,
	})

	// The expired slots are reusable, but a denied request cannot occupy them.
	assertLoginDecision(t, policy, start.Add(2*time.Second), bobIP, "bob", Decision{
		RetryAfter: 8 * time.Second, Reasons: ReasonGlobal,
	})
	assertLoginDecision(t, policy, start.Add(10*time.Second), charlieIP, "charlie", Decision{Allowed: true})
}

func TestLoginRatePolicyExpiryOrderSurvivesClockRollback(t *testing.T) {
	start := time.Unix(100, 0)
	policy := newTestLoginRatePolicy(t, start, policyConfigForTest(
		trackedBucketConfig{bucketConfig{2, time.Second}, 2, 5 * time.Second},
		trackedBucketConfig{bucketConfig{1, time.Second}, 4, 5 * time.Second},
		bucketConfig{10, time.Second},
		2,
	))
	firstIP := netip.MustParseAddr("192.0.2.1")
	secondIP := netip.MustParseAddr("192.0.2.2")
	newIP := netip.MustParseAddr("192.0.2.3")
	assertLoginDecision(t, policy, start, firstIP, "alice", Decision{Allowed: true})
	assertLoginDecision(t, policy, start.Add(4*time.Second), secondIP, "bob", Decision{Allowed: true})
	assertLoginDecision(t, policy, start.Add(2*time.Second), firstIP, "alice", Decision{Allowed: true})
	assertLoginDecision(t, policy, start.Add(7*time.Second), newIP, "charlie", Decision{
		RetryAfter: 2 * time.Second, Reasons: ReasonIPCapacity,
	})
	assertLoginDecision(t, policy, start.Add(9*time.Second), newIP, "charlie", Decision{Allowed: true})
}

func TestLoginRatePolicyValidatesRetentionAndClock(t *testing.T) {
	standard := trackedBucketConfig{bucketConfig{2, time.Second}, 4, 2 * time.Second}
	config := policyConfigForTest(standard, standard, bucketConfig{10, time.Second}, 2)
	clock := func() time.Time { return time.Unix(100, 0) }
	if _, err := New(config, clock, keepAccountKey); err != nil {
		t.Fatalf("rejected TTL at exact full refill duration: %v", err)
	}
	if _, err := New(config, nil, keepAccountKey); err == nil {
		t.Fatal("accepted a nil clock")
	}
	if _, err := New(config, clock, nil); err == nil {
		t.Fatal("accepted a nil account normalizer")
	}

	for _, tc := range []struct {
		name  string
		ip    trackedBucketConfig
		acct  trackedBucketConfig
		error string
	}{
		{"IP cap must be positive", trackedBucketConfig{standard.bucketConfig, 0, standard.ttl}, standard, "IP budget"},
		{"account cap must be positive", standard, trackedBucketConfig{standard.bucketConfig, -1, standard.ttl}, "account budget"},
		{"IP TTL is too short", trackedBucketConfig{standard.bucketConfig, 4, standard.ttl - time.Nanosecond}, standard, "IP budget"},
		{"account TTL is too short", standard, trackedBucketConfig{standard.bucketConfig, 4, 0}, "account budget"},
	} {
		t.Run(tc.name, func(t *testing.T) {
			config := policyConfigForTest(tc.ip, tc.acct, bucketConfig{10, time.Second}, 2)
			if _, err := New(config, clock, keepAccountKey); err == nil || !strings.Contains(err.Error(), tc.error) {
				t.Fatalf("got %v, expected %s configuration error", err, tc.error)
			}
		})
	}
}

func TestLoginRatePolicyReadsClockOnceUnderLock(t *testing.T) {
	start := time.Unix(100, 0)
	var policy *Policy
	var calls int
	clock := func() time.Time {
		calls++
		if policy != nil && policy.mu.TryLock() {
			policy.mu.Unlock()
			t.Error("clock read without the policy mutex held")
		}
		return start
	}
	var err error
	policy, err = New(policyConfigForTest(
		testTrackedBucket(2, time.Second), testTrackedBucket(1, time.Second),
		bucketConfig{2, time.Second}, 2,
	), clock, keepAccountKey)
	if err != nil {
		t.Fatal(err)
	}
	calls = 0
	if decision, err := policy.TryTake(netip.MustParseAddr("192.0.2.1"), "alice"); !decision.Allowed || err != nil {
		t.Fatalf("got (%+v, %v), expected an allowed request", decision, err)
	}
	if calls != 1 {
		t.Fatalf("called the clock %d times in one decision", calls)
	}
}

func TestLoginRatePolicyConcurrentAdmissionAtCapacityAndExpiry(t *testing.T) {
	const requests = 64
	start := time.Unix(100, 0)
	policy := newTestLoginRatePolicy(t, start, policyConfigForTest(
		trackedBucketConfig{bucketConfig{2, time.Second}, 7, 2 * time.Second},
		trackedBucketConfig{bucketConfig{1, time.Second}, 3, 2 * time.Second},
		bucketConfig{requests, time.Second},
		2,
	))

	for wave := range 2 {
		policy.now = start.Add(time.Duration(wave) * 2 * time.Second)
		ready := make(chan struct{})
		decisions := make(chan Decision, requests)
		var workers sync.WaitGroup
		for i := range requests {
			workers.Go(func() {
				ip := netip.AddrFrom4([4]byte{192, 0, 2, byte(wave*requests + i + 1)})
				username := fmt.Sprintf("user%d", wave*requests+i)
				<-ready
				decision, err := policy.TryTake(ip, username)
				if err != nil {
					t.Errorf("unexpected decision error: %v", err)
				}
				decisions <- decision
			})
		}
		close(ready)
		workers.Wait()
		close(decisions)

		got := make(map[Decision]int)
		for decision := range decisions {
			got[decision]++
		}
		if len(got) != 3 ||
			got[Decision{Allowed: true}] != 3 ||
			got[Decision{Allowed: true, Reasons: ReasonAccountCapacity}] != 4 ||
			got[Decision{RetryAfter: 2 * time.Second, Reasons: ReasonIPCapacity}] != requests-7 {
			t.Fatalf("wave %d: unexpected decision counts: %v", wave, got)
		}
		assertTableInvariant(t, &policy.byIP, 7)
		assertTableInvariant(t, &policy.byAccount, 3)
	}
}

func assertLoginDecision(
	t *testing.T,
	policy *loginPolicyFixture,
	now time.Time,
	ip netip.Addr,
	name string,
	want Decision,
) {
	t.Helper()
	policy.now = now
	if got, err := policy.TryTake(ip, name); got != want || err != nil {
		t.Fatalf("at %s: got %+v, %v, want %+v", now, got, err, want)
	}
}
