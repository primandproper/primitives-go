package ratelimiting

import (
	"context"
	"math"
	"sync"
	"testing"
	"testing/synctest"
	"time"

	"github.com/shoenig/test"
	"github.com/shoenig/test/must"
)

func TestNewAllowOptions(T *testing.T) {
	T.Parallel()

	T.Run("costs one by default and skips nil options", func(t *testing.T) {
		t.Parallel()

		resolved, err := NewAllowOptions(nil)
		must.NoError(t, err)
		test.EqOp(t, 1, resolved.Cost)
	})

	T.Run("refuses a cost below one", func(t *testing.T) {
		t.Parallel()

		for _, cost := range []int64{0, -5} {
			_, err := NewAllowOptions(WithCost(cost))
			test.ErrorIs(t, err, ErrInvalidCost)
		}
	})
}

func TestInMemoryRateLimiter_Decision(T *testing.T) {
	T.Parallel()

	// decide consults limiter about one key, inside a synctest bubble where time
	// only moves when a test sleeps.
	decide := func(t *testing.T, limiter *InMemoryRateLimiter, opts ...AllowOption) Decision {
		t.Helper()

		decision, err := limiter.Allow(t.Context(), "key", opts...)
		must.NoError(t, err)

		return decision
	}

	T.Run("charges a request its cost", func(t *testing.T) {
		t.Parallel()

		synctest.Test(t, func(t *testing.T) {
			limiter := newTestLimiter(t, 1, 10)
			now := time.Now()

			test.True(t, decide(t, limiter, WithCost(5)).Allowed)
			test.True(t, decide(t, limiter, WithCost(5)).Allowed)

			refused := decide(t, limiter, WithCost(5))
			test.False(t, refused.Allowed)
			test.EqOp(t, 10, refused.Limit)
			test.EqOp(t, 0, refused.Remaining)
			test.EqOp(t, 5*time.Second, refused.RetryAfter)
			test.True(t, refused.ResetAt.Equal(now.Add(10*time.Second)))
		})
	})

	T.Run("waiting out RetryAfter is enough, and a refusal does not extend it", func(t *testing.T) {
		t.Parallel()

		synctest.Test(t, func(t *testing.T) {
			// A rate whose token interval is not a whole number of nanoseconds.
			limiter := newTestLimiter(t, 3, 1)

			allowed := decide(t, limiter)
			must.True(t, allowed.Allowed)
			test.EqOp(t, time.Duration(0), allowed.RetryAfter)

			first := decide(t, limiter)
			must.False(t, first.Allowed)
			test.EqOp(t, first, decide(t, limiter))

			time.Sleep(first.RetryAfter)
			test.True(t, decide(t, limiter).Allowed)
		})
	})

	T.Run("gives no estimate where no wait would help", func(t *testing.T) {
		t.Parallel()

		synctest.Test(t, func(t *testing.T) {
			// More than the bucket holds.
			limiter := newTestLimiter(t, 1, 3)
			refused := decide(t, limiter, WithCost(math.MaxInt64))
			test.False(t, refused.Allowed)
			test.EqOp(t, 3, refused.Remaining)
			test.EqOp(t, time.Duration(0), refused.RetryAfter)

			// A bucket that holds nothing.
			refused = decide(t, newTestLimiter(t, 10, 0))
			test.False(t, refused.Allowed)
			test.EqOp(t, time.Duration(0), refused.RetryAfter)

			// A bucket that never refills.
			limiter = newTestLimiter(t, 0, 1)
			test.True(t, decide(t, limiter).Allowed)

			refused = decide(t, limiter)
			test.False(t, refused.Allowed)
			test.EqOp(t, time.Duration(0), refused.RetryAfter)
			test.True(t, refused.ResetAt.IsZero())
		})
	})

	T.Run("an infinite rate is always full", func(t *testing.T) {
		t.Parallel()

		synctest.Test(t, func(t *testing.T) {
			limiter := newTestLimiter(t, math.Inf(1), 2)

			for range 5 {
				test.EqOp(t, Decision{Allowed: true, Limit: 2, Remaining: 2, ResetAt: time.Now()}, decide(t, limiter))
			}
		})
	})

	T.Run("rejects an invalid cost", func(t *testing.T) {
		t.Parallel()

		limiter := newTestLimiter(t, 1, 1)

		_, err := limiter.Allow(t.Context(), "key", WithCost(0))
		test.ErrorIs(t, err, ErrInvalidCost)
	})

	T.Run("concurrent callers each see their own balance", func(t *testing.T) {
		t.Parallel()

		// A balance read apart from the spend would be seen by two callers.
		const burst = 64

		limiter := newTestLimiter(t, 0.001, burst)

		var (
			wg   sync.WaitGroup
			mu   sync.Mutex
			seen = map[int64]bool{}
		)

		for range burst {
			wg.Go(func() {
				decision, err := limiter.Allow(context.Background(), "key")
				test.NoError(t, err)

				mu.Lock()
				defer mu.Unlock()

				seen[decision.Remaining] = true
			})
		}

		wg.Wait()
		test.MapLen(t, burst, seen)
	})
}
