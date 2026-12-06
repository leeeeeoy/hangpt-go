package auth

import (
	"math"
	"testing"
	"time"
)

func TestRetryAfterSecondsRoundsUp(t *testing.T) {
	for _, tc := range []struct {
		delay time.Duration
		want  int64
	}{
		{-time.Second, 0},
		{0, 0},
		{time.Nanosecond, 1},
		{time.Second - time.Nanosecond, 1},
		{time.Second, 1},
		{time.Second + time.Nanosecond, 2},
		{time.Duration(math.MaxInt64), 9_223_372_037},
	} {
		if got := retryAfterSeconds(tc.delay); got != tc.want {
			t.Errorf("delay %s: got %d seconds, want %d", tc.delay, got, tc.want)
		}
	}
}
