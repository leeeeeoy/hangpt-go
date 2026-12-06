package auth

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
	policy := newTestLoginRatePolicy(t, start, loginRatePolicyConfig{
		ip:                    trackedBucketConfig{bucketConfig{2, time.Second}, 1, 5 * time.Second},
		account:               trackedBucketConfig{bucketConfig{1, time.Second}, 4, 5 * time.Second},
		global:                bucketConfig{10, time.Second},
		depletedAccountIPCost: 2,
	})

	activeIP := netip.MustParseAddr("192.0.2.1")
	newIP := netip.MustParseAddr("192.0.2.2")
	assertLoginDecision(t, policy, start, activeIP, "alice", loginRateDecision{allowed: true})
	assertLoginDecision(t, policy, start.Add(2*time.Second), newIP, "bob", loginRateDecision{retryAfter: 3 * time.Second, reasons: loginReasonIPCapacity})
	assertLoginDecision(t, policy, start.Add(3*time.Second), activeIP, "charlie", loginRateDecision{allowed: true})
	assertLoginDecision(t, policy, start.Add(5*time.Second), newIP, "bob", loginRateDecision{retryAfter: 3 * time.Second, reasons: loginReasonIPCapacity})
	assertLoginDecision(t, policy, start.Add(8*time.Second-time.Nanosecond), newIP, "bob", loginRateDecision{retryAfter: time.Nanosecond, reasons: loginReasonIPCapacity})
	assertLoginDecision(t, policy, start.Add(8*time.Second), newIP, "bob", loginRateDecision{allowed: true})
}

func TestLoginRatePolicyDebitingOldestMovesItsExpiryBehindOtherEntries(t *testing.T) {
	start := time.Unix(100, 0)
	policy := newTestLoginRatePolicy(t, start, loginRatePolicyConfig{
		ip:                    trackedBucketConfig{bucketConfig{2, time.Second}, 2, 5 * time.Second},
		account:               testTrackedBucket(1, time.Second),
		global:                bucketConfig{10, time.Second},
		depletedAccountIPCost: 2,
	})
	firstIP := netip.MustParseAddr("192.0.2.1")
	secondIP := netip.MustParseAddr("192.0.2.2")
	newIP := netip.MustParseAddr("192.0.2.3")
	assertLoginDecision(t, policy, start, firstIP, "alice", loginRateDecision{allowed: true})
	assertLoginDecision(t, policy, start.Add(time.Second), secondIP, "bob", loginRateDecision{allowed: true})
	assertLoginDecision(t, policy, start.Add(2*time.Second), firstIP, "dana", loginRateDecision{allowed: true})
	assertLoginDecision(t, policy, start.Add(5*time.Second), newIP, "charlie", loginRateDecision{
		retryAfter: time.Second, reasons: loginReasonIPCapacity,
	})
	assertLoginDecision(t, policy, start.Add(6*time.Second), newIP, "charlie", loginRateDecision{allowed: true})
	assertLoginDecision(t, policy, start.Add(6*time.Second), secondIP, "bob", loginRateDecision{
		retryAfter: time.Second, reasons: loginReasonIPCapacity,
	})
}

func TestLoginRatePolicyAccountCapacityUsesWeightedPath(t *testing.T) {
	start := time.Unix(100, 0)
	policy := newTestLoginRatePolicy(t, start, loginRatePolicyConfig{
		ip:                    trackedBucketConfig{bucketConfig{2, 4 * time.Second}, 3, 8 * time.Second},
		account:               trackedBucketConfig{bucketConfig{1, time.Second}, 1, 3 * time.Second},
		global:                bucketConfig{10, time.Second},
		depletedAccountIPCost: 2,
	})
	ip := netip.MustParseAddr("192.0.2.1")
	fallbackIP := netip.MustParseAddr("192.0.2.2")

	assertLoginDecision(t, policy, start, ip, "alice", loginRateDecision{allowed: true})
	assertLoginDecision(t, policy, start, fallbackIP, "bob", loginRateDecision{
		allowed: true, reasons: loginReasonAccountCapacity,
	})
	assertLoginDecision(t, policy, start, fallbackIP, "bob", loginRateDecision{
		retryAfter: 4 * time.Second, reasons: loginReasonAccountCapacity | loginReasonIP,
	})
	assertLoginDecision(t, policy, start.Add(2*time.Second), fallbackIP, "bob", loginRateDecision{
		retryAfter: 2 * time.Second, reasons: loginReasonAccountCapacity | loginReasonIP,
	})
	assertLoginDecision(t, policy, start.Add(3*time.Second), fallbackIP, "bob", loginRateDecision{
		retryAfter: time.Second, reasons: loginReasonIP,
	})
	assertLoginDecision(t, policy, start.Add(4*time.Second), fallbackIP, "bob", loginRateDecision{allowed: true})
}

func TestLoginRatePolicyWeightedDebitDoesNotRenewAccount(t *testing.T) {
	start := time.Unix(100, 0)
	policy := newTestLoginRatePolicy(t, start, loginRatePolicyConfig{
		ip:                    trackedBucketConfig{bucketConfig{2, time.Second}, 3, 2 * time.Second},
		account:               trackedBucketConfig{bucketConfig{1, 4 * time.Second}, 1, 4 * time.Second},
		global:                bucketConfig{10, time.Second},
		depletedAccountIPCost: 2,
	})
	ip := netip.MustParseAddr("192.0.2.1")
	fallbackIP := netip.MustParseAddr("192.0.2.2")
	assertLoginDecision(t, policy, start, ip, "alice", loginRateDecision{allowed: true})
	assertLoginDecision(t, policy, start.Add(time.Second), fallbackIP, "alice", loginRateDecision{
		allowed: true, reasons: loginReasonAccountDepleted,
	})
	assertLoginDecision(t, policy, start.Add(4*time.Second), fallbackIP, "bob", loginRateDecision{allowed: true})
}

func TestLoginRatePolicyRejectionDoesNotRenewOrReserveSlots(t *testing.T) {
	start := time.Unix(100, 0)
	policy := newTestLoginRatePolicy(t, start, loginRatePolicyConfig{
		ip:                    trackedBucketConfig{bucketConfig{3, 500 * time.Millisecond}, 1, 2 * time.Second},
		account:               trackedBucketConfig{bucketConfig{1, time.Second}, 1, 2 * time.Second},
		global:                bucketConfig{2, 10 * time.Second},
		depletedAccountIPCost: 2,
	})
	ip := netip.MustParseAddr("192.0.2.1")
	bobIP := netip.MustParseAddr("192.0.2.2")
	charlieIP := netip.MustParseAddr("192.0.2.3")
	assertLoginDecision(t, policy, start, ip, "alice", loginRateDecision{allowed: true})
	assertLoginDecision(t, policy, start, ip, "alice", loginRateDecision{allowed: true, reasons: loginReasonAccountDepleted})

	// Both keyed budgets can pay a normal request, but the global budget
	// cannot. Rejecting it must preserve both expiration deadlines.
	assertLoginDecision(t, policy, start.Add(time.Second), ip, "alice", loginRateDecision{
		retryAfter: 9 * time.Second, reasons: loginReasonGlobal,
	})
	assertLoginDecision(t, policy, start.Add(time.Second), bobIP, "bob", loginRateDecision{
		retryAfter: 9 * time.Second, reasons: loginReasonIPCapacity | loginReasonGlobal,
	})

	// The expired slots are reusable, but a denied request cannot occupy them.
	assertLoginDecision(t, policy, start.Add(2*time.Second), bobIP, "bob", loginRateDecision{
		retryAfter: 8 * time.Second, reasons: loginReasonGlobal,
	})
	assertLoginDecision(t, policy, start.Add(10*time.Second), charlieIP, "charlie", loginRateDecision{allowed: true})
}

func TestLoginRatePolicyExpiryOrderSurvivesClockRollback(t *testing.T) {
	start := time.Unix(100, 0)
	policy := newTestLoginRatePolicy(t, start, loginRatePolicyConfig{
		ip:                    trackedBucketConfig{bucketConfig{2, time.Second}, 2, 5 * time.Second},
		account:               trackedBucketConfig{bucketConfig{1, time.Second}, 4, 5 * time.Second},
		global:                bucketConfig{10, time.Second},
		depletedAccountIPCost: 2,
	})
	firstIP := netip.MustParseAddr("192.0.2.1")
	secondIP := netip.MustParseAddr("192.0.2.2")
	newIP := netip.MustParseAddr("192.0.2.3")
	assertLoginDecision(t, policy, start, firstIP, "alice", loginRateDecision{allowed: true})
	assertLoginDecision(t, policy, start.Add(4*time.Second), secondIP, "bob", loginRateDecision{allowed: true})
	assertLoginDecision(t, policy, start.Add(2*time.Second), firstIP, "alice", loginRateDecision{allowed: true})
	assertLoginDecision(t, policy, start.Add(7*time.Second), newIP, "charlie", loginRateDecision{
		retryAfter: 2 * time.Second, reasons: loginReasonIPCapacity,
	})
	assertLoginDecision(t, policy, start.Add(9*time.Second), newIP, "charlie", loginRateDecision{allowed: true})
}

func TestLoginRatePolicyValidatesRetentionAndClock(t *testing.T) {
	standard := trackedBucketConfig{bucketConfig{2, time.Second}, 4, 2 * time.Second}
	config := loginRatePolicyConfig{standard, standard, bucketConfig{10, time.Second}, 2}
	clock := func() time.Time { return time.Unix(100, 0) }
	if _, err := newLoginRatePolicy(config, clock); err != nil {
		t.Fatalf("rejected TTL at exact full refill duration: %v", err)
	}
	if _, err := newLoginRatePolicy(config, nil); err == nil {
		t.Fatal("accepted a nil clock")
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
			config.ip, config.account = tc.ip, tc.acct
			if _, err := newLoginRatePolicy(config, clock); err == nil || !strings.Contains(err.Error(), tc.error) {
				t.Fatalf("got %v, expected %s configuration error", err, tc.error)
			}
		})
	}
}

func TestLoginRatePolicyReadsClockOnceUnderLock(t *testing.T) {
	start := time.Unix(100, 0)
	var policy *loginRatePolicy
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
	policy, err = newLoginRatePolicy(loginRatePolicyConfig{
		ip: testTrackedBucket(2, time.Second), account: testTrackedBucket(1, time.Second),
		global: bucketConfig{2, time.Second}, depletedAccountIPCost: 2,
	}, clock)
	if err != nil {
		t.Fatal(err)
	}
	calls = 0
	if decision, err := policy.tryTake(netip.MustParseAddr("192.0.2.1"), "alice"); !decision.allowed || err != nil {
		t.Fatalf("got (%+v, %v), expected an allowed request", decision, err)
	}
	if calls != 1 {
		t.Fatalf("called the clock %d times in one decision", calls)
	}
}

func TestLoginRatePolicyConcurrentAdmissionAtCapacityAndExpiry(t *testing.T) {
	const requests = 64
	start := time.Unix(100, 0)
	policy := newTestLoginRatePolicy(t, start, loginRatePolicyConfig{
		ip:                    trackedBucketConfig{bucketConfig{2, time.Second}, 7, 2 * time.Second},
		account:               trackedBucketConfig{bucketConfig{1, time.Second}, 3, 2 * time.Second},
		global:                bucketConfig{requests, time.Second},
		depletedAccountIPCost: 2,
	})

	for wave := range 2 {
		policy.now = start.Add(time.Duration(wave) * 2 * time.Second)
		ready := make(chan struct{})
		decisions := make(chan loginRateDecision, requests)
		var workers sync.WaitGroup
		for i := range requests {
			workers.Go(func() {
				ip := netip.AddrFrom4([4]byte{192, 0, 2, byte(wave*requests + i + 1)})
				username := fmt.Sprintf("user%d", wave*requests+i)
				<-ready
				decision, err := policy.tryTake(ip, username)
				if err != nil {
					t.Errorf("unexpected decision error: %v", err)
				}
				decisions <- decision
			})
		}
		close(ready)
		workers.Wait()
		close(decisions)

		got := make(map[loginRateDecision]int)
		for decision := range decisions {
			got[decision]++
		}
		if len(got) != 3 ||
			got[loginRateDecision{allowed: true}] != 3 ||
			got[loginRateDecision{allowed: true, reasons: loginReasonAccountCapacity}] != 4 ||
			got[loginRateDecision{retryAfter: 2 * time.Second, reasons: loginReasonIPCapacity}] != requests-7 {
			t.Fatalf("wave %d: unexpected decision counts: %v", wave, got)
		}
	}
}

func assertLoginDecision(t *testing.T, policy *loginPolicyFixture, now time.Time, ip netip.Addr, name string, want loginRateDecision) {
	t.Helper()
	policy.now = now
	if got, err := policy.tryTake(ip, name); got != want || err != nil {
		t.Fatalf("at %s: got %+v, %v, want %+v", now, got, err, want)
	}
}
