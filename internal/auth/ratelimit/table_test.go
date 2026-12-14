package ratelimit

import (
	"net/netip"
	"testing"
	"time"
)

func TestPolicyExpiryAndRollbackPreserveTableInvariants(t *testing.T) {
	start := time.Unix(100, 0)
	policy := newTestLoginRatePolicy(t, start, policyConfigForTest(
		trackedBucketConfig{bucketConfig{2, 2 * time.Second}, 3, 5 * time.Second},
		trackedBucketConfig{bucketConfig{1, 5 * time.Second}, 3, 5 * time.Second},
		bucketConfig{10, time.Second}, 2,
	))
	for _, step := range []struct {
		elapsed time.Duration
		client  byte
		account string
		want    Decision
		entries int
	}{
		{0, 1, "alice", Decision{Allowed: true}, 1},
		{2 * time.Second, 2, "bob", Decision{Allowed: true}, 2},
		// This request purges Alice before admitting Charlie.
		{5 * time.Second, 3, "charlie", Decision{Allowed: true}, 2},
		// The rewind cannot restore Alice's old balance. She creates a fresh
		// entry whose expiry follows the latest committed debit at t=5.
		{4 * time.Second, 1, "alice", Decision{Allowed: true}, 3},
		{7 * time.Second, 4, "dana", Decision{Allowed: true}, 3},
		{9 * time.Second, 5, "eric", Decision{RetryAfter: time.Second, Reasons: ReasonIPCapacity}, 3},
		{10 * time.Second, 5, "eric", Decision{Allowed: true}, 2},
	} {
		ip := netip.AddrFrom4([4]byte{192, 0, 2, step.client})
		assertLoginDecision(t, policy, start.Add(step.elapsed), ip, step.account, step.want)
		assertTableInvariant(t, &policy.byIP, step.entries)
		assertTableInvariant(t, &policy.byAccount, step.entries)
	}
}

func assertTableInvariant[K comparable](t *testing.T, table *bucketTable[K], wantEntries int) {
	t.Helper()
	if len(table.entries) != wantEntries || table.expiry.Len() != wantEntries || wantEntries > table.maxEntries {
		t.Fatalf("table has %d mapped and %d listed entries, want %d (limit %d)",
			len(table.entries), table.expiry.Len(), wantEntries, table.maxEntries)
	}
	var previous *bucketEntry[K]
	visited := 0
	for node := table.expiry.Front(); node != nil; node = node.Next() {
		visited++
		if visited > wantEntries {
			t.Fatal("expiry traversal exceeds the mapped entry count")
		}
		entry := node.Value.(*bucketEntry[K])
		if table.entries[entry.key] != node {
			t.Fatalf("list node is not indexed by key %v", entry.key)
		}
		if previous != nil && entry.expiresAt.Before(previous.expiresAt) {
			t.Fatalf(
				"expiry for key %v (%s) precedes %v (%s)",
				entry.key,
				entry.expiresAt,
				previous.key,
				previous.expiresAt,
			)
		}
		previous = entry
	}
	if visited != wantEntries {
		t.Fatalf("expiry traversal visited %d entries, want %d", visited, wantEntries)
	}
}
