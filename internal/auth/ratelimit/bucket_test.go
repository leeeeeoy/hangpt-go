package ratelimit

import (
	"math"
	"testing"
	"time"
)

func TestTokenBucketRefillsAtBoundary(t *testing.T) {
	start := time.Unix(100, 0)
	bucket, err := newTokenBucket(1, time.Second, start)
	if err != nil {
		t.Fatal(err)
	}

	for _, step := range []struct {
		after time.Duration
		allow bool
		wait  time.Duration
	}{
		{0, true, 0},
		{0, false, time.Second},
		{time.Second - time.Nanosecond, false, time.Nanosecond},
		{time.Second, true, 0},
	} {
		allowed, wait, err := bucket.tryTake(start.Add(step.after), 1)
		if allowed != step.allow || wait != step.wait || err != nil {
			t.Fatalf(
				"after %s: got (%v, %s, %v), want (%v, %s, nil)",
				step.after,
				allowed,
				wait,
				err,
				step.allow,
				step.wait,
			)
		}
	}
}

func TestNewTokenBucketValidatesConfiguration(t *testing.T) {
	start := time.Unix(100, 0)
	for _, tc := range []struct {
		name     string
		burst    int
		interval time.Duration
	}{
		{"zero burst", 0, time.Second},
		{"negative burst", -1, time.Second},
		{"zero interval", 1, 0},
		{"negative interval", 1, -time.Second},
		{"capacity overflow", 2, time.Duration(math.MaxInt64/2) + 1},
	} {
		t.Run(tc.name, func(t *testing.T) {
			if _, err := newTokenBucket(tc.burst, tc.interval, start); err == nil {
				t.Fatal("accepted invalid configuration")
			}
		})
	}
	if _, err := newTokenBucket(1, time.Duration(math.MaxInt64), start); err != nil {
		t.Fatalf("rejected maximum representable capacity: %v", err)
	}
}

func TestTokenBucketRejectsInvalidCostWithoutChangingState(t *testing.T) {
	start := time.Unix(100, 0)
	bucket, err := newTokenBucket(2, time.Second, start)
	if err != nil {
		t.Fatal(err)
	}
	if allowed, _, err := bucket.tryTake(start, 1); !allowed || err != nil {
		t.Fatalf("initial request: allowed=%v, err=%v", allowed, err)
	}
	for _, cost := range []int{0, -1, 3, math.MaxInt} {
		if allowed, wait, err := bucket.tryTake(start.Add(3*time.Second), cost); allowed || wait != 0 || err == nil {
			t.Errorf("accepted invalid cost %d: allowed=%v, wait=%s, err=%v", cost, allowed, wait, err)
		}
	}
	if allowed, wait, err := bucket.tryTake(start.Add(500*time.Millisecond), 2); allowed ||
		wait != 500*time.Millisecond || err != nil {
		t.Fatalf("valid request after invalid costs: allowed=%v, wait=%s, err=%v", allowed, wait, err)
	}

	var uninitialized tokenBucket
	if allowed, wait, err := uninitialized.tryTake(start, 1); allowed || wait != 0 || err == nil {
		t.Fatalf("uninitialized bucket: allowed=%v, wait=%s, err=%v", allowed, wait, err)
	}
}

func TestTokenBucketVariableCostAndBurstCap(t *testing.T) {
	start := time.Unix(100, 0)
	bucket, err := newTokenBucket(3, time.Second, start)
	if err != nil {
		t.Fatal(err)
	}
	assertTokenTake(t, &bucket, start, 2, true, 0)
	assertTokenTake(t, &bucket, start, 2, false, time.Second)
	assertTokenTake(t, &bucket, start, 1, true, 0)
	assertTokenTake(t, &bucket, start.Add(time.Hour), 3, true, 0)
	assertTokenTake(t, &bucket, start.Add(time.Hour), 1, false, time.Second)
}

func TestTokenBucketClockRollback(t *testing.T) {
	start := time.Unix(100, 0)
	bucket, err := newTokenBucket(1, 2*time.Second, start)
	if err != nil {
		t.Fatal(err)
	}
	assertTokenTake(t, &bucket, start, 1, true, 0)
	assertTokenTake(t, &bucket, start.Add(time.Second), 1, false, time.Second)
	assertTokenTake(t, &bucket, start.Add(-time.Second), 1, false, 3*time.Second)
	assertTokenTake(t, &bucket, start.Add(time.Second), 1, false, time.Second)
	assertTokenTake(t, &bucket, start.Add(2*time.Second), 1, true, 0)
}

func TestTokenBucketCanSpendExistingBalanceDuringClockRollback(t *testing.T) {
	start := time.Unix(100, 0)
	bucket, err := newTokenBucket(2, time.Second, start)
	if err != nil {
		t.Fatal(err)
	}
	assertTokenTake(t, &bucket, start, 1, true, 0)
	assertTokenTake(t, &bucket, start.Add(-time.Second), 1, true, 0)
	assertTokenTake(t, &bucket, start, 1, false, time.Second)
}

func TestTokenBucketDurationLimits(t *testing.T) {
	start := time.Unix(100, 0)
	maxDuration := time.Duration(math.MaxInt64)
	bucket, err := newTokenBucket(1, maxDuration, start)
	if err != nil {
		t.Fatal(err)
	}
	assertTokenTake(t, &bucket, start, 1, true, 0)
	assertTokenTake(t, &bucket, start.Add(-time.Second), 1, false, maxDuration)
	assertTokenTake(t, &bucket, start.Add(maxDuration/2), 1, false, maxDuration-maxDuration/2)
	assertTokenTake(t, &bucket, start.Add(maxDuration).Add(time.Hour), 1, true, 0)
}

func assertTokenTake(
	t *testing.T,
	bucket *tokenBucket,
	now time.Time,
	cost int,
	wantAllowed bool,
	wantWait time.Duration,
) {
	t.Helper()
	allowed, wait, err := bucket.tryTake(now, cost)
	if allowed != wantAllowed || wait != wantWait || err != nil {
		t.Fatalf(
			"cost %d at %s: got (%v, %s, %v), want (%v, %s, nil)",
			cost,
			now,
			allowed,
			wait,
			err,
			wantAllowed,
			wantWait,
		)
	}
}
