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
	ip, account, global   bucketConfig
	depletedAccountIPCost int
}

// loginRatePolicy owns the process-wide budget and the budgets for each client
// IP and normalized login name. A login name does not have to exist in the DB.
type loginRatePolicy struct {
	mu                    sync.Mutex
	global                tokenBucket
	byIP                  map[netip.Addr]tokenBucket
	byAccount             map[string]tokenBucket
	fullIP, fullAccount   tokenBucket
	depletedAccountIPCost int
}

func newLoginRatePolicy(config loginRatePolicyConfig, now time.Time) (*loginRatePolicy, error) {
	ip, err := newTokenBucket(config.ip.burst, config.ip.refillInterval, now)
	if err != nil {
		return nil, fmt.Errorf("IP budget: %w", err)
	}
	account, err := newTokenBucket(config.account.burst, config.account.refillInterval, now)
	if err != nil {
		return nil, fmt.Errorf("account budget: %w", err)
	}
	global, err := newTokenBucket(config.global.burst, config.global.refillInterval, now)
	if err != nil {
		return nil, fmt.Errorf("global budget: %w", err)
	}
	if config.depletedAccountIPCost <= 1 || config.depletedAccountIPCost > config.ip.burst {
		return nil, errors.New("depleted account IP cost must exceed one and fit the IP burst capacity")
	}
	return &loginRatePolicy{
		global:                global,
		byIP:                  make(map[netip.Addr]tokenBucket),
		byAccount:             make(map[string]tokenBucket),
		fullIP:                ip,
		fullAccount:           account,
		depletedAccountIPCost: config.depletedAccountIPCost,
	}, nil
}

// The caller supplies a trusted client IP. Each decision uses the same now
// across all buckets. A retry delay is advisory and assumes no competing use.
func (p *loginRatePolicy) tryTake(now time.Time, ip netip.Addr, username string) (bool, time.Duration, error) {
	if !ip.IsValid() || ip.Zone() != "" {
		return false, 0, errors.New("invalid client IP")
	}
	ip = ip.Unmap()
	username = strings.ToLower(username)
	if !ValidUsername(username) {
		return false, 0, errors.New("invalid login name")
	}

	p.mu.Lock()
	defer p.mu.Unlock()

	// Work on value copies so rejecting a request leaves all budgets intact.
	ipBucket, exists := p.byIP[ip]
	if !exists {
		ipBucket = p.fullIP
		ipBucket.lastRefill = now
	}
	accountBucket, exists := p.byAccount[username]
	if !exists {
		accountBucket = p.fullAccount
		accountBucket.lastRefill = now
	}
	globalBucket := p.global

	accountAllowed, accountWait, err := accountBucket.tryTake(now, 1)
	if err != nil {
		return false, 0, err
	}
	ipCost := 1
	if !accountAllowed {
		ipCost = p.depletedAccountIPCost
	}
	normalIPBucket := ipBucket
	ipAllowed, ipWait, err := ipBucket.tryTake(now, ipCost)
	if err != nil {
		return false, 0, err
	}
	globalAllowed, globalWait, err := globalBucket.tryTake(now, 1)
	if err != nil {
		return false, 0, err
	}
	if !ipAllowed || !globalAllowed {
		wait := max(ipWait, globalWait)
		if !accountAllowed {
			// The account may refill before the IP can pay the weighted cost.
			_, normalIPWait, err := normalIPBucket.tryTake(now, 1)
			if err != nil {
				return false, 0, err
			}
			wait = min(wait, max(accountWait, normalIPWait, globalWait))
		}
		return false, wait, nil
	}

	p.global = globalBucket
	p.byIP[ip] = ipBucket
	if accountAllowed {
		p.byAccount[username] = accountBucket
	}
	return true, 0, nil
}
