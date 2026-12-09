package auth

import (
	"context"

	"github.com/hangpt/internal/auth/ratelimit"
)

type loginLogKey struct{}

// LoginLog carries a request's login outcomes to its outer logger. Only the
// login handler writes to it, and the logger reads it after the handler returns.
type LoginLog struct {
	RateDecision ratelimit.Decision
	HashOutcome  string
}

func WithLoginLog(ctx context.Context, dst *LoginLog) context.Context {
	return context.WithValue(ctx, loginLogKey{}, dst)
}

func loginLogFromContext(ctx context.Context) *LoginLog {
	dst, _ := ctx.Value(loginLogKey{}).(*LoginLog)
	return dst
}
