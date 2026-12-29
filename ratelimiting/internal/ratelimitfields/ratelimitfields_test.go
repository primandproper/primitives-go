package ratelimitfields

import (
	"math"
	"testing"
	"time"

	"github.com/primandproper/primitives-go/v3/ratelimiting"

	"github.com/shoenig/test"
)

func TestNew(T *testing.T) {
	T.Parallel()

	now := time.Date(2026, time.March, 1, 12, 0, 0, 0, time.UTC)

	for _, tc := range []struct {
		name     string
		expected Fields
		decision ratelimiting.Decision
	}{
		{name: "no limit stated", decision: ratelimiting.Decision{Allowed: true, ResetAt: now}},
		{
			name:     "a reset rounds up",
			decision: ratelimiting.Decision{Limit: 10, Remaining: 3, ResetAt: now.Add(1200 * time.Millisecond)},
			expected: Fields{Limit: "10", Remaining: "3", Reset: "2"},
		},
		{
			name:     "a reset already past is zero",
			decision: ratelimiting.Decision{Limit: 10, Remaining: 10, ResetAt: now.Add(-time.Second)},
			expected: Fields{Limit: "10", Remaining: "10", Reset: "0"},
		},
		{
			name:     "an unknown reset is empty",
			decision: ratelimiting.Decision{Limit: 10},
			expected: Fields{Limit: "10", Remaining: "0"},
		},
		{
			name: "a reset is never before the retry",
			decision: ratelimiting.Decision{
				Limit:      1,
				RetryAfter: time.Second + time.Microsecond,
				ResetAt:    now.Add(time.Second - time.Microsecond),
			},
			expected: Fields{Limit: "1", Remaining: "0", Reset: "2"},
		},
	} {
		T.Run(tc.name, func(t *testing.T) {
			t.Parallel()

			actual, ok := New(&tc.decision, now)
			test.EqOp(t, tc.expected, actual)
			test.EqOp(t, tc.expected.Limit != "", ok)
		})
	}
}

func TestSeconds(T *testing.T) {
	T.Parallel()

	T.Run("rounds up without overflowing", func(t *testing.T) {
		t.Parallel()

		test.EqOp(t, 0, Seconds(-time.Second))
		test.EqOp(t, 0, Seconds(0))
		test.EqOp(t, 1, Seconds(time.Nanosecond))
		test.EqOp(t, 1, Seconds(time.Second))
		test.EqOp(t, math.MaxInt64/int64(time.Second)+1, Seconds(math.MaxInt64))
	})
}
