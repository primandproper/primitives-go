package ratelimiting

import (
	"slices"
	"testing"
	"time"

	"github.com/primandproper/primitives-go/v3/clock"
	clockmock "github.com/primandproper/primitives-go/v3/clock/mock"

	"github.com/shoenig/test"
	"github.com/shoenig/test/must"
	"pgregory.net/rapid"
)

// propertyMaxAdvance keeps a run's clock well inside the range of Unix
// nanoseconds, which is how the limiter stamps a key.
const propertyMaxAdvance = 365 * 24 * time.Hour

var propertyLimiterKeys = []string{"", "a", "b"}

// propertyBuckets is what a limiter is configured with.
type propertyBuckets struct {
	RequestsPerSec float64
	BurstSize      int
}

// propertyBucketsGen leaves out negative values, which ratelimiting/config refuses, and
// infinite and NaN rates, under which there is no bound to check.
func propertyBucketsGen() *rapid.Generator[propertyBuckets] {
	return rapid.Custom(func(t *rapid.T) propertyBuckets {
		return propertyBuckets{
			RequestsPerSec: rapid.OneOf(
				rapid.SampledFrom([]float64{0, 1e-12, 0.1, 1, 3, 1000}),
				rapid.Float64Range(0, 10_000),
			).Draw(t, "requestsPerSec"),
			BurstSize: rapid.IntRange(0, 10).Draw(t, "burstSize"),
		}
	})
}

// steppedClock is a clock that moves only when a test moves it, and whose ticker
// never fires. The tests sweep for themselves, so that a sweep is a step rapid
// can place, and can remove when it shrinks.
type steppedClock struct {
	clock.Clock
	now time.Time
}

func newSteppedClock() *steppedClock {
	c := &steppedClock{now: time.Date(2026, time.January, 1, 0, 0, 0, 0, time.UTC)}
	c.Clock = &clockmock.ClockMock{
		NowFunc: func() time.Time { return c.now },
		NewTickerFunc: func(time.Duration) clock.Ticker {
			return &clockmock.TickerMock{
				ChanFunc: func() <-chan time.Time { return nil },
				StopFunc: func() {},
			}
		},
	}

	return c
}

// advance moves the clock by nothing, by a nanosecond, by part of a window, or
// by enough for a key to go idle.
func (c *steppedClock) advance(t *rapid.T, buckets propertyBuckets) {
	window := limiterWindow(buckets.RequestsPerSec, buckets.BurstSize)

	c.now = c.now.Add(rapid.OneOf(
		rapid.SampledFrom([]time.Duration{0, 1, min(window, propertyMaxAdvance), min(window, propertyMaxAdvance/3) * 3}),
		rapid.Map(rapid.Int64Range(0, int64(min(window, propertyMaxAdvance))), func(n int64) time.Duration {
			return time.Duration(n)
		}),
	).Draw(t, "advance"))
}

func newPropertyLimiter(t *rapid.T, c clock.Clock, buckets propertyBuckets) *InMemoryRateLimiter {
	// The bound is one the keys reach and never cross. Crossing it is
	// documented to forgive what the evicted keys owed.
	limiter, err := NewInMemoryRateLimiter(buckets.RequestsPerSec, buckets.BurstSize,
		WithClock(c), WithMaxLimiters(len(propertyLimiterKeys)))
	must.NoError(t, err)

	return limiter
}

// TestProperty_InMemoryRateLimiter_BoundsEveryWindow checks each key against the
// token bucket's promise, in every window that starts and ends on a call the
// limiter allowed. No other window can hold more for its length.
func TestProperty_InMemoryRateLimiter_BoundsEveryWindow(T *testing.T) {
	T.Parallel()

	type admission struct {
		at   time.Time
		cost int64
	}

	rapid.Check(T, func(t *rapid.T) {
		buckets := propertyBucketsGen().Draw(t, "buckets")
		c := newSteppedClock()

		limiter := newPropertyLimiter(t, c, buckets)
		defer func() { must.NoError(t, limiter.Close()) }()

		admitted := map[string][]admission{}

		t.Repeat(map[string]func(*rapid.T){
			"advance": func(t *rapid.T) { c.advance(t, buckets) },
			"sweep":   func(t *rapid.T) { limiter.sweep(t.Context()) },
			"allow": func(t *rapid.T) {
				key := rapid.SampledFrom(propertyLimiterKeys).Draw(t, "key")
				cost := rapid.Int64Range(1, int64(buckets.BurstSize)+1).Draw(t, "cost")

				decision, err := limiter.Allow(t.Context(), key, WithCost(cost))
				must.NoError(t, err)

				if !decision.Allowed {
					return
				}

				admitted[key] = append(admitted[key], admission{at: c.now, cost: cost})

				// The bucket forgives a deficit worth less than a nanosecond.
				// The second term is for float64 rounding.
				tolerance := buckets.RequestsPerSec/float64(time.Second) + 1e-6

				var total int64
				for _, first := range slices.Backward(admitted[key]) {
					total += first.cost

					bound := float64(buckets.BurstSize) + buckets.RequestsPerSec*c.now.Sub(first.at).Seconds()
					must.LessEq(t, bound+tolerance, float64(total),
						must.Sprintf("key %q in the %s since %s", key, c.now.Sub(first.at), first.at))
				}
			},
		})
	})
}

// TestProperty_InMemoryRateLimiter_IsolatesKeys compares a limiter shared by
// every key with limiters that each serve one, and which are never swept. The
// decisions have to be the same: neither another key's calls nor the eviction of
// an idle key may show in them.
func TestProperty_InMemoryRateLimiter_IsolatesKeys(T *testing.T) {
	T.Parallel()

	rapid.Check(T, func(t *rapid.T) {
		buckets := propertyBucketsGen().Draw(t, "buckets")
		c := newSteppedClock()

		shared := newPropertyLimiter(t, c, buckets)
		defer func() { must.NoError(t, shared.Close()) }()

		alone := map[string]*InMemoryRateLimiter{}
		for _, key := range propertyLimiterKeys {
			alone[key] = newPropertyLimiter(t, c, buckets)
		}

		defer func() {
			for _, limiter := range alone {
				must.NoError(t, limiter.Close())
			}
		}()

		t.Repeat(map[string]func(*rapid.T){
			"advance": func(t *rapid.T) { c.advance(t, buckets) },
			"sweep":   func(t *rapid.T) { shared.sweep(t.Context()) },
			"allow": func(t *rapid.T) {
				key := rapid.SampledFrom(propertyLimiterKeys).Draw(t, "key")
				cost := WithCost(rapid.Int64Range(1, int64(buckets.BurstSize)+1).Draw(t, "cost"))

				expected, err := alone[key].Allow(t.Context(), key, cost)
				must.NoError(t, err)

				actual, err := shared.Allow(t.Context(), key, cost)
				must.NoError(t, err)

				test.Eq(t, expected, actual)
			},
		})
	})
}
