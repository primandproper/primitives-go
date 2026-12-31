package redis

import (
	"testing"
	"time"

	clockmock "github.com/primandproper/primitives-go/v3/clock/mock"
	"github.com/primandproper/primitives-go/v3/ratelimiting"
	"github.com/primandproper/primitives-go/v3/testutils/containers/redistest"

	"github.com/redis/go-redis/v9"
	"github.com/shoenig/test"
	"github.com/shoenig/test/must"
)

// slowRate refills one request every 100 seconds. A test expecting a refusal
// needs a window that outlasts any stall between two calls. A window of a second
// or less does not: it can slide while a loaded machine is still making the next
// call, and the limiter then rightly allows the request.
const slowRate = 0.01

// ageEntriesScript moves every entry in a window back by ARGV[1] milliseconds,
// which is what the limiter sees once that much time has passed.
const ageEntriesScript = `
local members = redis.call('ZRANGE', KEYS[1], 0, -1)
for _, member in ipairs(members) do
    redis.call('ZINCRBY', KEYS[1], -tonumber(ARGV[1]), member)
end
return #members
`

// newContainerBackedLimiter stands up a Redis and returns a limiter over it.
func newContainerBackedLimiter(t *testing.T, requestsPerSec float64, burstSize int) *RateLimiter {
	t.Helper()

	return newNamedLimiter(t, redistest.Address(t, redistest.Start(t)), "test", requestsPerSec, burstSize)
}

// newNamedLimiter returns a limiter called name over the Redis at address, so a
// test can put several on one Redis.
func newNamedLimiter(t *testing.T, address, name string, requestsPerSec float64, burstSize int, opts ...Option) *RateLimiter {
	t.Helper()

	limiter, err := NewRedisRateLimiter(
		t.Context(),
		Config{Name: name, Addresses: []string{address}},
		requestsPerSec,
		burstSize,
		opts...,
	)
	must.NoError(t, err)
	t.Cleanup(func() { _ = limiter.Close() })

	return limiter
}

// TestRateLimiter_Container exercises the Lua script against a real Redis.
// The unit tests stub Eval, so this is the only thing that catches a script
// that a stub happily accepts and Redis rejects.
func TestRateLimiter_Container(T *testing.T) {
	T.Parallel()

	T.Run("allows up to the burst and then refuses", func(t *testing.T) {
		t.Parallel()

		limiter := newContainerBackedLimiter(t, slowRate, 3)

		for range 3 {
			decision, err := limiter.Allow(t.Context(), "burst-key")
			must.NoError(t, err)
			test.True(t, decision.Allowed)
		}

		decision, err := limiter.Allow(t.Context(), "burst-key")
		must.NoError(t, err)
		test.False(t, decision.Allowed)
	})

	T.Run("keeps keys independent", func(t *testing.T) {
		t.Parallel()

		limiter := newContainerBackedLimiter(t, slowRate, 1)

		decision, err := limiter.Allow(t.Context(), "key-a")
		must.NoError(t, err)
		must.True(t, decision.Allowed)

		decision, err = limiter.Allow(t.Context(), "key-b")
		must.NoError(t, err)
		test.True(t, decision.Allowed)

		decision, err = limiter.Allow(t.Context(), "key-a")
		must.NoError(t, err)
		test.False(t, decision.Allowed)
	})

	T.Run("estimates the wait for a saturated window", func(t *testing.T) {
		t.Parallel()

		// One per 100 seconds with a burst of one: the entry just written falls
		// out of the window at most 100 seconds from now.
		limiter := newContainerBackedLimiter(t, slowRate, 1)

		decision, err := limiter.Allow(t.Context(), "hint-key")
		must.NoError(t, err)
		must.True(t, decision.Allowed)

		decision, err = limiter.Allow(t.Context(), "hint-key")
		must.NoError(t, err)
		must.False(t, decision.Allowed)

		delay := decision.RetryAfter
		test.Greater(t, time.Duration(0), delay)
		test.LessEq(t, 100*time.Second, delay)
	})

	T.Run("charges a request its cost", func(t *testing.T) {
		t.Parallel()

		limiter := newContainerBackedLimiter(t, 0.1, 10)

		for _, remaining := range []int64{5, 0} {
			decision, err := limiter.Allow(t.Context(), "cost-key", ratelimiting.WithCost(5))
			must.NoError(t, err)
			test.True(t, decision.Allowed)
			test.EqOp(t, 10, decision.Limit)
			test.EqOp(t, remaining, decision.Remaining)
			test.EqOp(t, time.Duration(0), decision.RetryAfter)
		}

		decision, err := limiter.Allow(t.Context(), "cost-key", ratelimiting.WithCost(5))
		must.NoError(t, err)
		test.False(t, decision.Allowed)
	})

	T.Run("a refused cost spends nothing, and waits only for what it needs", func(t *testing.T) {
		t.Parallel()

		// Three tokens per 30s, spent a second apart.
		limiter := newContainerBackedLimiter(t, 0.1, 3)

		for range 2 {
			decision, err := limiter.Allow(t.Context(), "partial-key")
			must.NoError(t, err)
			must.True(t, decision.Allowed)

			time.Sleep(time.Second)
		}

		// One is left, so two need the first entry to leave and three need both.
		two, err := limiter.Allow(t.Context(), "partial-key", ratelimiting.WithCost(2))
		must.NoError(t, err)
		test.False(t, two.Allowed)
		test.EqOp(t, 1, two.Remaining)

		three, err := limiter.Allow(t.Context(), "partial-key", ratelimiting.WithCost(3))
		must.NoError(t, err)
		test.False(t, three.Allowed)
		test.EqOp(t, 1, three.Remaining)
		test.Greater(t, two.RetryAfter+500*time.Millisecond, three.RetryAfter)

		// No wait makes room for more than the limit.
		four, err := limiter.Allow(t.Context(), "partial-key", ratelimiting.WithCost(4))
		must.NoError(t, err)
		test.False(t, four.Allowed)
		test.EqOp(t, time.Duration(0), four.RetryAfter)

		one, err := limiter.Allow(t.Context(), "partial-key")
		must.NoError(t, err)
		test.True(t, one.Allowed)
	})

	T.Run("replicas whose clocks disagree enforce one limit", func(t *testing.T) {
		t.Parallel()

		// A two-second window, so that timing entries by either clock would put
		// the other's outside it.
		const (
			skew   = 5 * time.Second
			window = 2 * time.Second
			burst  = 4
		)

		address := redistest.Address(t, redistest.Start(t))
		skewed := func(by time.Duration) *RateLimiter {
			return newNamedLimiter(t, address, "skewed", burst/window.Seconds(), burst,
				WithClock(&clockmock.ClockMock{NowFunc: func() time.Time { return time.Now().Add(by) }}))
		}
		behind, ahead := skewed(0), skewed(skew)

		for i, limiter := range []*RateLimiter{behind, ahead, behind, ahead} {
			decision, err := limiter.Allow(t.Context(), "skew-key")
			must.NoError(t, err)
			must.True(t, decision.Allowed)
			test.EqOp(t, int64(burst-1-i), decision.Remaining)
		}

		for _, limiter := range []*RateLimiter{ahead, behind} {
			decision, err := limiter.Allow(t.Context(), "skew-key")
			must.NoError(t, err)
			test.False(t, decision.Allowed)
			test.Greater(t, time.Duration(0), decision.RetryAfter)
			test.LessEq(t, window, decision.RetryAfter)

			// The reset is on the clock of the replica that reports it.
			untilReset := decision.ResetAt.Sub(limiter.clock.Now())
			test.Greater(t, time.Duration(0), untilReset)
			test.LessEq(t, window, untilReset)
		}
	})

	T.Run("lets a refused key back in once its window slides", func(t *testing.T) {
		t.Parallel()

		limiter := newContainerBackedLimiter(t, slowRate, 1)

		decision, err := limiter.Allow(t.Context(), "sliding-key")
		must.NoError(t, err)
		must.True(t, decision.Allowed)

		decision, err = limiter.Allow(t.Context(), "sliding-key")
		must.NoError(t, err)
		must.False(t, decision.Allowed)

		// Age the window by exactly the hint rather than sleeping it out: a
		// window short enough to sleep through is short enough to slide before
		// the refusal above.
		aged, err := limiter.client.Eval(t.Context(), ageEntriesScript,
			[]string{limiter.redisKey("sliding-key")},
			decision.RetryAfter.Milliseconds(),
		).Int64()
		must.NoError(t, err)
		must.EqOp(t, 1, aged)

		decision, err = limiter.Allow(t.Context(), "sliding-key")
		must.NoError(t, err)
		test.True(t, decision.Allowed)
	})
}

// TestRateLimiter_Container_Names covers several limiters on one Redis, all
// consulted with the same key.
func TestRateLimiter_Container_Names(T *testing.T) {
	T.Parallel()

	const key = "ip:203.0.113.7"

	T.Run("exhausting one limiter leaves another its full allowance", func(t *testing.T) {
		t.Parallel()

		// Slow enough that neither window slides during the test.
		const burst = 3

		address := redistest.Address(t, redistest.Start(t))
		first := newNamedLimiter(t, address, "first", 0.01, burst)
		second := newNamedLimiter(t, address, "second", 0.01, burst)

		for _, limiter := range []*RateLimiter{first, second} {
			for range burst {
				decision, err := limiter.Allow(t.Context(), key)
				must.NoError(t, err)
				test.True(t, decision.Allowed)
			}

			decision, err := limiter.Allow(t.Context(), key)
			must.NoError(t, err)
			test.False(t, decision.Allowed)
		}
	})

	T.Run("a loose limiter's traffic does not reset a strict one", func(t *testing.T) {
		t.Parallel()

		address := redistest.Address(t, redistest.Start(t))
		// Two, not one: on a shared set the loose limiter's own entry would fill
		// an allowance of one and hide that the strict limiter's was erased.
		const strictBurst = 2
		strict := newNamedLimiter(t, address, "login", 0.01, strictBurst)
		// Ten per 10ms: a window short enough to outlast, so that a shared set
		// would have the strict limiter's entry trimmed from it.
		loose := newNamedLimiter(t, address, "api", 1000, 10)

		for range strictBurst {
			decision, err := strict.Allow(t.Context(), key)
			must.NoError(t, err)
			must.True(t, decision.Allowed)
		}

		time.Sleep(50 * time.Millisecond)

		decision, err := loose.Allow(t.Context(), key)
		must.NoError(t, err)
		must.True(t, decision.Allowed)

		decision, err = strict.Allow(t.Context(), key)
		must.NoError(t, err)
		test.False(t, decision.Allowed)
	})

	T.Run("the key written to Redis includes the name", func(t *testing.T) {
		t.Parallel()

		address := redistest.Address(t, redistest.Start(t))
		limiter := newNamedLimiter(t, address, "login", 0.01, 1)

		decision, err := limiter.Allow(t.Context(), key)
		must.NoError(t, err)
		must.True(t, decision.Allowed)

		client := redis.NewClient(&redis.Options{Addr: address})
		t.Cleanup(func() { _ = client.Close() })

		keys, err := client.Keys(t.Context(), "*").Result()
		must.NoError(t, err)
		test.Eq(t, []string{"ratelimit:login:" + key}, keys)
	})
}
