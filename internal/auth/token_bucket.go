package auth

import (
	"errors"
	"math"
	"time"
)

const maxDuration = time.Duration(math.MaxInt64)

// tokenBucket stores time credit. A caller sharing a bucket must serialize access.
type tokenBucket struct {
	refillInterval time.Duration
	maxBalance     time.Duration
	balance        time.Duration
	lastRefill     time.Time
}

func newTokenBucket(burst int, refillInterval time.Duration, now time.Time) (tokenBucket, error) {
	if burst <= 0 || refillInterval <= 0 {
		return tokenBucket{}, errors.New("token bucket burst and refill interval must be positive")
	}
	if time.Duration(burst) > maxDuration/refillInterval {
		return tokenBucket{}, errors.New("token bucket capacity overflows time.Duration")
	}
	capacity := time.Duration(burst) * refillInterval
	return tokenBucket{
		refillInterval: refillInterval,
		maxBalance:     capacity,
		balance:        capacity,
		lastRefill:     now,
	}, nil
}

// tryTake's retry delay assumes that no other request spends the available credit.
func (b *tokenBucket) tryTake(now time.Time, cost int) (allowed bool, retryAfter time.Duration, err error) {
	if b.refillInterval <= 0 {
		return false, 0, errors.New("token bucket is uninitialized")
	}
	if cost <= 0 || time.Duration(cost) > b.maxBalance/b.refillInterval {
		return false, 0, errors.New("token cost must be positive and no greater than burst capacity")
	}
	required := time.Duration(cost) * b.refillInterval
	if elapsed := now.Sub(b.lastRefill); elapsed > 0 {
		b.balance += min(elapsed, b.maxBalance-b.balance)
		b.lastRefill = now
	}
	if b.balance < required {
		retryAfter = required - b.balance
		if rollback := b.lastRefill.Sub(now); rollback > 0 {
			retryAfter += min(rollback, maxDuration-retryAfter)
		}
		return false, retryAfter, nil
	}
	b.balance -= required
	return true, 0, nil
}

func retryAfterSeconds(delay time.Duration) int64 {
	if delay <= 0 {
		return 0
	}
	seconds := delay / time.Second
	if delay%time.Second != 0 {
		seconds++
	}
	return int64(seconds)
}
