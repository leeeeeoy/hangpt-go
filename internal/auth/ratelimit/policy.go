package ratelimit

import (
	"errors"
	"fmt"
	"net/netip"
	"sync"
	"time"
)

type bucketConfig struct {
	burst          int
	refillInterval time.Duration
}

// Config sets the burst and time per token for each budget. IP and account
// budgets also have independent entry limits and time-to-live settings.
type Config struct {
	IPBurst          int
	IPRefillInterval time.Duration
	IPMaxEntries     int
	IPTTL            time.Duration

	AccountBurst          int
	AccountRefillInterval time.Duration
	AccountMaxEntries     int
	AccountTTL            time.Duration

	GlobalBurst          int
	GlobalRefillInterval time.Duration

	// DepletedAccountIPCost also applies when a new account cannot get a slot.
	DepletedAccountIPCost int
}

// Reason flags describe the budgets involved in a decision.
type Reason uint8

const (
	// ReasonIP means the IP bucket could not pay its cost.
	ReasonIP Reason = 1 << iota
	// ReasonGlobal means the process-wide bucket had no token.
	ReasonGlobal
	// ReasonIPCapacity means the IP table had no slot for a new IP.
	ReasonIPCapacity
	// ReasonAccountCapacity means a new account used the weighted path because the account table was full.
	ReasonAccountCapacity
	// ReasonAccountDepleted means a tracked account used the weighted path because it had no token.
	ReasonAccountDepleted
)

// Decision reports admission, an advisory retry delay, and internal reason flags.
// An allowed request may have an account-related reason and zero delay.
type Decision struct {
	Allowed    bool
	RetryAfter time.Duration
	Reasons    Reason
}

// Policy owns the process-wide budget and the budgets for each client
// IP and normalized login name. A login name does not have to exist in the DB.
// Construct a Policy with New and share it by pointer.
type Policy struct {
	mu                    sync.Mutex
	clock                 func() time.Time
	normalizeAccount      func(string) (string, bool)
	lastDebit             time.Time
	global                tokenBucket
	byIP                  bucketTable[netip.Addr]
	byAccount             bucketTable[string]
	depletedAccountIPCost int
}

// New constructs a process-local policy. normalizeAccount applies the caller's
// username rules and returns its canonical key. It must be safe for concurrent use.
// The clock should consistently return samples from the same time source.
func New(config Config, clock func() time.Time, normalizeAccount func(string) (string, bool)) (*Policy, error) {
	if clock == nil {
		return nil, errors.New("login policy requires a clock")
	}

	if normalizeAccount == nil {
		return nil, errors.New("login policy requires an account normalizer")
	}

	ip, err := newBucketTable[netip.Addr](trackedBucketConfig{
		bucketConfig{config.IPBurst, config.IPRefillInterval}, config.IPMaxEntries, config.IPTTL,
	})
	if err != nil {
		return nil, fmt.Errorf("IP budget: %w", err)
	}

	account, err := newBucketTable[string](trackedBucketConfig{
		bucketConfig{config.AccountBurst, config.AccountRefillInterval}, config.AccountMaxEntries, config.AccountTTL,
	})
	if err != nil {
		return nil, fmt.Errorf("account budget: %w", err)
	}

	global, err := newTokenBucket(config.GlobalBurst, config.GlobalRefillInterval, time.Time{})
	if err != nil {
		return nil, fmt.Errorf("global budget: %w", err)
	}
	if config.DepletedAccountIPCost <= 1 || config.DepletedAccountIPCost > config.IPBurst {
		return nil, errors.New("depleted account IP cost must exceed one and fit the IP burst capacity")
	}
	now := clock()
	global.lastRefill = now
	return &Policy{
		clock:                 clock,
		normalizeAccount:      normalizeAccount,
		lastDebit:             now,
		global:                global,
		byIP:                  ip,
		byAccount:             account,
		depletedAccountIPCost: config.DepletedAccountIPCost,
	}, nil
}

// TryTake evaluates one request. The caller supplies a trusted client IP. The clock is sampled once with the
// mutex held. A retry delay is advisory and assumes no competing use.
func (p *Policy) TryTake(ip netip.Addr, username string) (Decision, error) {
	if !ip.IsValid() || ip.Zone() != "" {
		return Decision{}, errors.New("invalid client IP")
	}
	ip = ip.Unmap()
	username, valid := p.normalizeAccount(username)
	if !valid || username == "" {
		return Decision{}, errors.New("invalid login name")
	}

	p.mu.Lock()
	defer p.mu.Unlock()
	now := p.clock()
	p.byIP.expire(now)
	p.byAccount.expire(now)

	// Cleanup is independent of admission. Only a successful request can
	// write the evaluated copies back or move an expiration deadline.
	globalBucket := p.global
	globalAllowed, globalWait, err := globalBucket.tryTake(now, 1)
	if err != nil {
		return Decision{}, err
	}
	var reasons Reason
	if !globalAllowed {
		reasons |= ReasonGlobal
	}

	ipBucket, ipCapacityWait := p.byIP.candidate(now, ip)
	if ipCapacityWait > 0 {
		return Decision{
			RetryAfter: max(ipCapacityWait, globalWait),
			Reasons:    reasons | ReasonIPCapacity,
		}, nil
	}

	accountBucket, accountWait := p.byAccount.candidate(now, username)
	var accountAllowed bool
	if accountWait > 0 {
		reasons |= ReasonAccountCapacity
	} else {
		accountAllowed, accountWait, err = accountBucket.tryTake(now, 1)
		if err != nil {
			return Decision{}, err
		}
		if !accountAllowed {
			reasons |= ReasonAccountDepleted
		}
	}

	ipCost := 1
	if !accountAllowed {
		ipCost = p.depletedAccountIPCost
	}
	normalIPBucket := ipBucket
	ipAllowed, ipWait, err := ipBucket.tryTake(now, ipCost)
	if err != nil {
		return Decision{}, err
	}
	if !ipAllowed {
		reasons |= ReasonIP
	}

	if !ipAllowed || !globalAllowed {
		wait := max(ipWait, globalWait)
		if !accountAllowed {
			// The account may refill or gain a slot before the IP can
			// pay the weighted cost.
			_, normalIPWait, err := normalIPBucket.tryTake(now, 1)
			if err != nil {
				return Decision{}, err
			}
			wait = min(wait, max(accountWait, normalIPWait, globalWait))
		}
		return Decision{RetryAfter: wait, Reasons: reasons}, nil
	}

	// A clock rollback must not move a debit earlier in expiry order.
	if now.After(p.lastDebit) {
		p.lastDebit = now
	}
	p.global = globalBucket
	p.byIP.commit(ip, ipBucket, p.lastDebit)
	if accountAllowed {
		p.byAccount.commit(username, accountBucket, p.lastDebit)
	}
	return Decision{Allowed: true, Reasons: reasons}, nil
}
