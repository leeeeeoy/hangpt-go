package auth

import (
	"context"

	"github.com/hangpt/internal/auth/ratelimit"
)

type loginDecisionKey struct{}

// WithLoginDecision lets the outer logger collect the decision for this
// request. The login handler writes to the destination synchronously.
func WithLoginDecision(ctx context.Context, dst *ratelimit.Decision) context.Context {
	return context.WithValue(ctx, loginDecisionKey{}, dst)
}

func recordLoginDecision(ctx context.Context, decision ratelimit.Decision) {
	if dst, _ := ctx.Value(loginDecisionKey{}).(*ratelimit.Decision); dst != nil {
		*dst = decision
	}
}
