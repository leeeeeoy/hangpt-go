package auth

import (
	"context"
	"encoding/hex"
	"errors"
	"log"
	"net/netip"
	"time"

	"github.com/alexedwards/argon2id"

	"github.com/hangpt/internal/auth/ratelimit"
)

var (
	errInvalidCredentials = errors.New("invalid credentials")
	errMissingClientIP    = errors.New("verified client IP is missing")
	errLoginRateLimited   = errors.New("login rate limit exceeded")
	errLoginUnavailable   = errors.New("login dependency unavailable")
	errTokenSigning       = errors.New("access token signing failed")
)

type loginUser struct {
	id           int64
	passwordHash string
}

type loginUserStore interface {
	findLoginUser(ctx context.Context, username string) (loginUser, bool, error)
}

type loginResult struct {
	token      string
	retryAfter time.Duration
}

type loginService struct {
	users          loginUserStore
	key            []byte
	dummyHash      string
	loginLimit     *ratelimit.Policy
	hashSlots      chan struct{}
	verifyPassword func(password, hash string) (bool, error)
}

func newLoginService(
	users loginUserStore,
	secret string,
	config ratelimit.Config,
	clock func() time.Time,
	maxConcurrentHashes int,
) (*loginService, error) {
	if maxConcurrentHashes < 1 {
		return nil, errors.New("password verification concurrency must be positive")
	}

	key, err := hex.DecodeString(secret)
	if err != nil || len(key) != 32 {
		return nil, errors.New("JWT_SECRET must be a 32-byte key encoded as 64 hex characters")
	}

	policy, err := ratelimit.New(config, clock, NormalizeUsername)
	if err != nil {
		return nil, err
	}

	hash, err := HashPassword("hangpt unused password")
	if err != nil {
		return nil, err
	}
	return &loginService{
		users:          users,
		key:            key,
		dummyHash:      hash,
		loginLimit:     policy,
		hashSlots:      make(chan struct{}, maxConcurrentHashes),
		verifyPassword: argon2id.ComparePasswordAndHash,
	}, nil
}

func (s *loginService) authenticate(
	ctx context.Context,
	ip netip.Addr,
	username, password string,
	loginLog *LoginLog,
) (loginResult, error) {
	username, validUsername := NormalizeUsername(username)
	if !validUsername || password == "" || len(password) > MaxPasswordBytes {
		return loginResult{}, errInvalidCredentials
	}
	if !ip.IsValid() || ip.Zone() != "" {
		return loginResult{}, errMissingClientIP
	}
	if err := ctx.Err(); err != nil {
		return loginResult{}, err
	}

	decision, err := s.loginLimit.TryTake(ip, username)
	// If cancellation arrived during evaluation, keep any debit already committed.
	if contextErr := ctx.Err(); contextErr != nil {
		return loginResult{}, contextErr
	}
	if err != nil {
		log.Printf("login rate policy failed: %v", err)
		return loginResult{}, errLoginUnavailable
	}

	if loginLog != nil {
		loginLog.RateDecision = decision
	}
	if !decision.Allowed {
		return loginResult{retryAfter: decision.RetryAfter}, errLoginRateLimited
	}

	lookupCtx, cancel := context.WithTimeout(ctx, 2*time.Second)
	user, found, err := s.users.findLoginUser(lookupCtx, username)
	cancel()
	if contextErr := ctx.Err(); contextErr != nil {
		return loginResult{}, contextErr
	}
	if err != nil {
		log.Printf("login lookup failed: %v", err)
		return loginResult{}, errLoginUnavailable
	}

	// Unknown users take the same password verification path as known users.
	hash := s.dummyHash
	if found {
		hash = user.passwordHash
	}

	match, err := s.checkPassword(ctx, password, hash)
	if contextErr := ctx.Err(); contextErr != nil {
		return loginResult{}, contextErr
	}
	if errors.Is(err, errHashSlotsFull) {
		if loginLog != nil {
			loginLog.HashOutcome = "saturated"
		}
		return loginResult{}, errHashSlotsFull
	}
	if err != nil && loginLog != nil {
		loginLog.HashOutcome = "error"
	}
	if !found || !match || err != nil {
		return loginResult{}, errInvalidCredentials
	}

	token, err := signToken(s.key, user.id, time.Now())
	if err != nil {
		log.Printf("access token signing failed: %v", err)
		return loginResult{}, errTokenSigning
	}
	return loginResult{token: token}, nil
}
