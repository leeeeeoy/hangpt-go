package ratelimit_test

import (
	"net/netip"
	"strings"
	"testing"
	"time"

	"github.com/hangpt/internal/auth"
	"github.com/hangpt/internal/auth/ratelimit"
)

func TestPolicyUsesAuthUsernameContract(t *testing.T) {
	start := time.Unix(100, 0)
	policy, err := ratelimit.New(ratelimit.Config{
		IPBurst: 3, IPRefillInterval: time.Second, IPMaxEntries: 1, IPTTL: time.Minute,
		AccountBurst: 1, AccountRefillInterval: time.Minute, AccountMaxEntries: 1, AccountTTL: time.Minute,
		GlobalBurst: 2, GlobalRefillInterval: time.Second,
		DepletedAccountIPCost: 2,
	}, func() time.Time { return start }, auth.NormalizeUsername)
	if err != nil {
		t.Fatal(err)
	}

	ip := netip.MustParseAddr("192.0.2.1")
	for _, name := range []string{"", "ab", "-alice", "alice smith", " alice", "alice/", "汉字名", strings.Repeat("a", 65)} {
		if decision, err := policy.TryTake(ip, name); err == nil || decision.Allowed ||
			decision.RetryAfter != 0 ||
			decision.Reasons != 0 {
			t.Errorf("invalid name %q: got %+v, %v", name, decision, err)
		}
	}
	for _, step := range []struct {
		name string
		want ratelimit.Decision
	}{
		{"KATE", ratelimit.Decision{Allowed: true}},
		{"Kate", ratelimit.Decision{Allowed: true, Reasons: ratelimit.ReasonAccountDepleted}},
	} {
		if got, err := policy.TryTake(ip, step.name); got != step.want || err != nil {
			t.Fatalf("name %q: got %+v, %v, want %+v", step.name, got, err, step.want)
		}
	}
}
