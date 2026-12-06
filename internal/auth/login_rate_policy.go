package auth

import (
	"errors"
	"fmt"
	"net/netip"
	"strings"
	"sync"
	"time"
)

type bucketConfig struct {
	burst          int
	refillInterval time.Duration
}

type loginRatePolicyConfig struct {
	ip, account           trackedBucketConfig
	global                bucketConfig
	depletedAccountIPCost int
}

type loginRateReason uint8

const (
	loginReasonIP loginRateReason = 1 << iota
	loginReasonGlobal
	loginReasonIPCapacity
	loginReasonAccountCapacity
	loginReasonAccountDepleted
)

// reasons records blockers and why a weighted cost applied. It is for internal
// use. An allowed request may have an account-related reason and zero delay.
type loginRateDecision struct {
	allowed    bool
	retryAfter time.Duration
	reasons    loginRateReason
}

// loginRatePolicy owns the process-wide budget and the budgets for each client
// IP and normalized login name. A login name does not have to exist in the DB.
type loginRatePolicy struct {
	mu                    sync.Mutex
	clock                 func() time.Time
	lastDebit             time.Time
	global                tokenBucket
	byIP                  loginBucketTable[netip.Addr]
	byAccount             loginBucketTable[string]
	depletedAccountIPCost int
}

func newLoginRatePolicy(config loginRatePolicyConfig, clock func() time.Time) (*loginRatePolicy, error) {
	if clock == nil {
		return nil, errors.New("login policy requires a clock")
	}
	ip, err := newLoginBucketTable[netip.Addr](config.ip)
	if err != nil {
		return nil, fmt.Errorf("IP budget: %w", err)
	}
	account, err := newLoginBucketTable[string](config.account)
	if err != nil {
		return nil, fmt.Errorf("account budget: %w", err)
	}
	global, err := newTokenBucket(config.global.burst, config.global.refillInterval, time.Time{})
	if err != nil {
		return nil, fmt.Errorf("global budget: %w", err)
	}
	if config.depletedAccountIPCost <= 1 || config.depletedAccountIPCost > config.ip.burst {
		return nil, errors.New("depleted account IP cost must exceed one and fit the IP burst capacity")
	}
	now := clock()
	global.lastRefill = now
	return &loginRatePolicy{
		clock:                 clock,
		lastDebit:             now,
		global:                global,
		byIP:                  ip,
		byAccount:             account,
		depletedAccountIPCost: config.depletedAccountIPCost,
	}, nil
}

// The caller supplies a trusted client IP. The clock is sampled once with the
// mutex held. A retry delay is advisory and assumes no competing use.
func (p *loginRatePolicy) tryTake(ip netip.Addr, username string) (loginRateDecision, error) {
	if !ip.IsValid() || ip.Zone() != "" {
		return loginRateDecision{}, errors.New("invalid client IP")
	}
	ip = ip.Unmap()
	username = strings.ToLower(username)
	if !ValidUsername(username) {
		return loginRateDecision{}, errors.New("invalid login name")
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
		return loginRateDecision{}, err
	}
	var reasons loginRateReason
	if !globalAllowed {
		reasons |= loginReasonGlobal
	}
	ipBucket, ipCapacityWait := p.byIP.candidate(now, ip)
	if ipCapacityWait > 0 {
		return loginRateDecision{
			retryAfter: max(ipCapacityWait, globalWait),
			reasons:    reasons | loginReasonIPCapacity,
		}, nil
	}

	accountBucket, accountWait := p.byAccount.candidate(now, username)
	var accountAllowed bool
	if accountWait > 0 {
		reasons |= loginReasonAccountCapacity
	} else {
		accountAllowed, accountWait, err = accountBucket.tryTake(now, 1)
		if err != nil {
			return loginRateDecision{}, err
		}
		if !accountAllowed {
			reasons |= loginReasonAccountDepleted
		}
	}
	ipCost := 1
	if !accountAllowed {
		ipCost = p.depletedAccountIPCost
	}
	normalIPBucket := ipBucket
	ipAllowed, ipWait, err := ipBucket.tryTake(now, ipCost)
	if err != nil {
		return loginRateDecision{}, err
	}
	if !ipAllowed {
		reasons |= loginReasonIP
	}
	if !ipAllowed || !globalAllowed {
		wait := max(ipWait, globalWait)
		if !accountAllowed {
			// The account may refill or gain a slot before the IP can
			// pay the weighted cost.
			_, normalIPWait, err := normalIPBucket.tryTake(now, 1)
			if err != nil {
				return loginRateDecision{}, err
			}
			wait = min(wait, max(accountWait, normalIPWait, globalWait))
		}
		return loginRateDecision{retryAfter: wait, reasons: reasons}, nil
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
	return loginRateDecision{allowed: true, reasons: reasons}, nil
}
