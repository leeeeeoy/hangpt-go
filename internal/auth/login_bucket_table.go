package auth

import (
	"container/list"
	"errors"
	"time"
)

type trackedBucketConfig struct {
	bucketConfig
	maxEntries int
	ttl        time.Duration
}

// loginBucketTable is accessed only with the policy mutex held. The list is
// ordered by the last committed debit, which is also expiration order.
type loginBucketTable[K comparable] struct {
	entries    map[K]*list.Element
	expiry     list.List
	full       tokenBucket
	maxEntries int
	ttl        time.Duration
}

type loginBucketEntry[K comparable] struct {
	key       K
	bucket    tokenBucket
	expiresAt time.Time
}

func newLoginBucketTable[K comparable](config trackedBucketConfig) (loginBucketTable[K], error) {
	full, err := newTokenBucket(config.burst, config.refillInterval, time.Time{})
	if err != nil {
		return loginBucketTable[K]{}, err
	}
	if config.maxEntries <= 0 {
		return loginBucketTable[K]{}, errors.New("maximum entry count must be positive")
	}
	if config.ttl < full.maxBalance {
		return loginBucketTable[K]{}, errors.New("TTL must be at least the time to refill an empty bucket")
	}
	return loginBucketTable[K]{
		entries:    make(map[K]*list.Element),
		full:       full,
		maxEntries: config.maxEntries,
		ttl:        config.ttl,
	}, nil
}

func (t *loginBucketTable[K]) expire(now time.Time) {
	for oldest := t.expiry.Front(); oldest != nil; oldest = t.expiry.Front() {
		entry := oldest.Value.(*loginBucketEntry[K])
		if entry.expiresAt.After(now) {
			return
		}
		delete(t.entries, entry.key)
		t.expiry.Remove(oldest)
	}
}

// candidate returns a value copy and, if the table is full for a new key,
// the time until the first entry expires. It never inserts or touches entries.
func (t *loginBucketTable[K]) candidate(now time.Time, key K) (tokenBucket, time.Duration) {
	if element := t.entries[key]; element != nil {
		return element.Value.(*loginBucketEntry[K]).bucket, 0
	}
	if len(t.entries) == t.maxEntries {
		oldest := t.expiry.Front().Value.(*loginBucketEntry[K])
		return tokenBucket{}, oldest.expiresAt.Sub(now)
	}
	bucket := t.full
	bucket.lastRefill = now
	return bucket, 0
}

// commit is called only for a candidate that paid its cost. debitAt must be
// nondecreasing, so extending a lifetime always moves the entry to the tail.
func (t *loginBucketTable[K]) commit(key K, bucket tokenBucket, debitAt time.Time) {
	expiresAt := debitAt.Add(t.ttl)
	if element := t.entries[key]; element != nil {
		entry := element.Value.(*loginBucketEntry[K])
		entry.bucket = bucket
		entry.expiresAt = expiresAt
		t.expiry.MoveToBack(element)
		return
	}
	entry := &loginBucketEntry[K]{key: key, bucket: bucket, expiresAt: expiresAt}
	t.entries[key] = t.expiry.PushBack(entry)
}
