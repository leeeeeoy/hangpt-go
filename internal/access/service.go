package access

import (
	"context"
	"errors"
	"net/netip"
	"strings"
	"time"
)

var (
	ErrInvalidIP    = errors.New("invalid client IP")
	ErrInvalidCIDR  = errors.New("invalid CIDR")
	ErrSelfBlock    = errors.New("rule would block the current connection")
	ErrRuleExists   = errors.New("access rule already exists")
	ErrRuleNotFound = errors.New("access rule not found")
)

const operationTimeout = 2 * time.Second

type Rule struct {
	ID   int64
	CIDR string
}

type RuleStore interface {
	IsBlocked(ctx context.Context, ip netip.Addr) (bool, error)
	List(ctx context.Context) ([]Rule, error)
	Create(ctx context.Context, network netip.Prefix) (Rule, error)
	Delete(ctx context.Context, id int64) (int64, error)
}

type Service struct {
	store RuleStore
}

func New(store RuleStore) *Service {
	return &Service{store: store}
}

func (s *Service) IsBlocked(ctx context.Context, ip netip.Addr) (bool, error) {
	if !validIP(ip) {
		return false, ErrInvalidIP
	}

	ctx, cancel := context.WithTimeout(ctx, operationTimeout)
	defer cancel()
	blocked, err := s.store.IsBlocked(ctx, ip.Unmap())
	if err != nil {
		return false, err
	}
	return blocked, nil
}

func (s *Service) List(ctx context.Context) ([]Rule, error) {
	ctx, cancel := context.WithTimeout(ctx, operationTimeout)
	defer cancel()
	return s.store.List(ctx)
}

func (s *Service) Create(ctx context.Context, cidr string, ip netip.Addr) (Rule, error) {
	network, err := netip.ParsePrefix(strings.TrimSpace(cidr))
	if err != nil || network.Addr().Is4In6() {
		return Rule{}, ErrInvalidCIDR
	}
	if !validIP(ip) {
		return Rule{}, ErrInvalidIP
	}

	network = network.Masked()
	if network.Contains(ip.Unmap()) {
		return Rule{}, ErrSelfBlock
	}

	ctx, cancel := context.WithTimeout(ctx, operationTimeout)
	defer cancel()
	return s.store.Create(ctx, network)
}

func (s *Service) Delete(ctx context.Context, id int64) (int64, error) {
	ctx, cancel := context.WithTimeout(ctx, operationTimeout)
	defer cancel()
	return s.store.Delete(ctx, id)
}

func validIP(ip netip.Addr) bool {
	return ip.IsValid() && ip.Zone() == ""
}
