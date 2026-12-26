package redis

import (
	"context"
	"errors"
	"testing"
	"time"

	"github.com/primandproper/primitives-go/v3/clock"
	clockmock "github.com/primandproper/primitives-go/v3/clock/mock"
	"github.com/primandproper/primitives-go/v3/observability"
	"github.com/primandproper/primitives-go/v3/observability/metrics"
	"github.com/primandproper/primitives-go/v3/observability/metrics/metricstest"
	metricsmock "github.com/primandproper/primitives-go/v3/observability/metrics/mock"
	metricsnoop "github.com/primandproper/primitives-go/v3/observability/metrics/noop"
	"github.com/primandproper/primitives-go/v3/ratelimiting"

	"github.com/redis/go-redis/v9"
	"github.com/shoenig/test"
	"github.com/shoenig/test/must"
	"go.opentelemetry.io/otel/metric"
)

type evalCall struct {
	ctx    context.Context
	script string
	keys   []string
	args   []any
}

type mockRedisClient struct {
	evalFunc   func(ctx context.Context, script string, keys []string, args ...any) *redis.Cmd
	closeFunc  func() error
	evalCalls  []evalCall
	closeCalls int
}

func (m *mockRedisClient) Eval(ctx context.Context, script string, keys []string, args ...any) *redis.Cmd {
	m.evalCalls = append(m.evalCalls, evalCall{ctx: ctx, script: script, keys: keys, args: args})
	return m.evalFunc(ctx, script, keys, args...)
}

func (m *mockRedisClient) Close() error {
	m.closeCalls++
	return m.closeFunc()
}

// scriptResult is what slidingWindowScript returns.
func scriptResult(allowed, remaining, retryMS, resetMS int64) []any {
	return []any{allowed, remaining, retryMS, resetMS}
}

func buildTestRateLimiter(t *testing.T) (*RateLimiter, *mockRedisClient) {
	t.Helper()

	client := &mockRedisClient{}
	mp := metricsnoop.NewMetricsProvider()

	allowedCounter, err := mp.NewInt64Counter(redisName + "_allowed")
	must.NoError(t, err)

	rejectedCounter, err := mp.NewInt64Counter(redisName + "_rejected")
	must.NoError(t, err)

	errorCounter, err := mp.NewInt64Counter(redisName + "_errors")
	must.NoError(t, err)

	return &RateLimiter{
		o11y:            observability.NewObserver(redisName, nil, nil),
		client:          client,
		clock:           clock.NewClock(),
		name:            "test",
		requestsPerSec:  10,
		burstSize:       20,
		allowedCounter:  allowedCounter,
		rejectedCounter: rejectedCounter,
		errorCounter:    errorCounter,
	}, client
}

func TestConfig_ValidateWithContext(T *testing.T) {
	T.Parallel()

	T.Run("standard", func(t *testing.T) {
		t.Parallel()

		ctx := t.Context()

		cfg := &Config{
			Name:      "test",
			Addresses: []string{"localhost:6379"},
		}

		test.NoError(t, cfg.ValidateWithContext(ctx))
	})

	T.Run("with empty addresses", func(t *testing.T) {
		t.Parallel()

		ctx := t.Context()

		cfg := &Config{
			Name:      "test",
			Addresses: []string{},
		}

		test.Error(t, cfg.ValidateWithContext(ctx))
	})

	T.Run("with nil addresses", func(t *testing.T) {
		t.Parallel()

		ctx := t.Context()

		cfg := &Config{Name: "test"}

		test.Error(t, cfg.ValidateWithContext(ctx))
	})

	for description, name := range map[string]string{
		"with no name":                "",
		"with a colon in the name":    "login:ip",
		"with whitespace in the name": "log in",
	} {
		T.Run(description, func(t *testing.T) {
			t.Parallel()

			cfg := &Config{Name: name, Addresses: []string{"localhost:6379"}}

			test.ErrorContains(t, cfg.ValidateWithContext(t.Context()), "name")
		})
	}
}

func TestNewRedisRateLimiter(T *testing.T) {
	T.Parallel()

	T.Run("with no addresses", func(t *testing.T) {
		t.Parallel()

		rl, err := NewRedisRateLimiter(t.Context(), Config{Name: "test"}, 10, 20)
		test.Error(t, err)
		test.Nil(t, rl)
	})

	T.Run("with no name", func(t *testing.T) {
		t.Parallel()

		rl, err := NewRedisRateLimiter(t.Context(), Config{Addresses: []string{"localhost:6379"}}, 10, 20)
		test.Error(t, err)
		test.Nil(t, rl)
	})

	T.Run("with single address", func(t *testing.T) {
		t.Parallel()

		cfg := Config{
			Name:      "test",
			Addresses: []string{"localhost:6379"},
			Username:  "user",
			Password:  "pass",
		}

		rl, err := NewRedisRateLimiter(t.Context(), cfg, 10, 20)
		test.NoError(t, err)
		test.NotNil(t, rl)
	})

	T.Run("with multiple addresses", func(t *testing.T) {
		t.Parallel()

		cfg := Config{
			Name:      "test",
			Addresses: []string{"localhost:6379", "localhost:6380"},
			Username:  "user",
			Password:  "pass",
		}

		rl, err := NewRedisRateLimiter(t.Context(), cfg, 10, 20)
		test.NoError(t, err)
		test.NotNil(t, rl)
	})

	T.Run("with error creating allowed counter", func(t *testing.T) {
		t.Parallel()

		cfg := Config{
			Name:      "test",
			Addresses: []string{"localhost:6379"},
		}

		mp := &metricsmock.ProviderMock{
			NewInt64CounterFunc: func(counterName string, _ ...metric.Int64CounterOption) (metrics.Int64Counter, error) {
				test.EqOp(t, redisName+"_allowed", counterName)
				return metricstest.Int64Counter(t, "x"), errors.New("counter error")
			},
		}

		rl, err := NewRedisRateLimiter(t.Context(), cfg, 10, 20, WithMetricsProvider(mp))
		test.Error(t, err)
		test.Nil(t, rl)

		test.SliceLen(t, 1, mp.NewInt64CounterCalls())
	})

	T.Run("with error creating rejected counter", func(t *testing.T) {
		t.Parallel()

		cfg := Config{
			Name:      "test",
			Addresses: []string{"localhost:6379"},
		}

		mp := &metricsmock.ProviderMock{
			NewInt64CounterFunc: func(counterName string, _ ...metric.Int64CounterOption) (metrics.Int64Counter, error) {
				switch counterName {
				case redisName + "_allowed":
					return metricstest.Int64Counter(t, "x"), nil
				case redisName + "_rejected":
					return metricstest.Int64Counter(t, "x"), errors.New("counter error")
				}
				t.Fatalf("unexpected NewInt64Counter call: %q", counterName)
				return nil, nil
			},
		}

		rl, err := NewRedisRateLimiter(t.Context(), cfg, 10, 20, WithMetricsProvider(mp))
		test.Error(t, err)
		test.Nil(t, rl)

		test.SliceLen(t, 2, mp.NewInt64CounterCalls())
	})

	T.Run("with error creating error counter", func(t *testing.T) {
		t.Parallel()

		cfg := Config{
			Name:      "test",
			Addresses: []string{"localhost:6379"},
		}

		mp := &metricsmock.ProviderMock{
			NewInt64CounterFunc: func(counterName string, _ ...metric.Int64CounterOption) (metrics.Int64Counter, error) {
				switch counterName {
				case redisName + "_allowed", redisName + "_rejected":
					return metricstest.Int64Counter(t, "x"), nil
				case redisName + "_errors":
					return metricstest.Int64Counter(t, "x"), errors.New("counter error")
				}
				t.Fatalf("unexpected NewInt64Counter call: %q", counterName)
				return nil, nil
			},
		}

		rl, err := NewRedisRateLimiter(t.Context(), cfg, 10, 20, WithMetricsProvider(mp))
		test.Error(t, err)
		test.Nil(t, rl)

		test.SliceLen(t, 3, mp.NewInt64CounterCalls())
	})
}

func Test_rateLimiter_Allow(T *testing.T) {
	T.Parallel()

	T.Run("allowed", func(t *testing.T) {
		t.Parallel()

		ctx := t.Context()
		rl, client := buildTestRateLimiter(t)

		cmd := redis.NewCmd(ctx)
		cmd.SetVal(scriptResult(1, 19, 0, 2000))
		client.evalFunc = func(_ context.Context, _ string, _ []string, _ ...any) *redis.Cmd { return cmd }

		decision, err := rl.Allow(ctx, "test-key")
		test.NoError(t, err)
		test.True(t, decision.Allowed)

		must.SliceLen(t, 1, client.evalCalls)
		test.EqOp(t, slidingWindowScript, client.evalCalls[0].script)
		test.Eq(t, []string{"ratelimit:test:test-key"}, client.evalCalls[0].keys)
	})

	T.Run("rejected", func(t *testing.T) {
		t.Parallel()

		ctx := t.Context()
		rl, client := buildTestRateLimiter(t)

		cmd := redis.NewCmd(ctx)
		cmd.SetVal(scriptResult(0, 0, 1500, 2000))
		client.evalFunc = func(_ context.Context, _ string, _ []string, _ ...any) *redis.Cmd { return cmd }

		decision, err := rl.Allow(ctx, "test-key")
		test.NoError(t, err)
		test.False(t, decision.Allowed)

		must.SliceLen(t, 1, client.evalCalls)
	})

	T.Run("passes burst as the window limit and does not truncate a fractional rate to zero", func(t *testing.T) {
		t.Parallel()

		ctx := t.Context()
		client := &mockRedisClient{}
		mp := metricsnoop.NewMetricsProvider()
		allowed, err := mp.NewInt64Counter(redisName + "_a")
		must.NoError(t, err)
		rejected, err := mp.NewInt64Counter(redisName + "_r")
		must.NoError(t, err)
		errc, err := mp.NewInt64Counter(redisName + "_e")
		must.NoError(t, err)

		// 0.5 rps with a burst of 3: the old int64(0.5)=0 limit rejected everything.
		rl := &RateLimiter{o11y: observability.NewObserver(redisName, nil, nil), client: client, clock: clock.NewClock(), requestsPerSec: 0.5, burstSize: 3, allowedCounter: allowed, rejectedCounter: rejected, errorCounter: errc}

		cmd := redis.NewCmd(ctx)
		cmd.SetVal(scriptResult(1, 19, 0, 2000))
		client.evalFunc = func(_ context.Context, _ string, _ []string, _ ...any) *redis.Cmd { return cmd }

		decision, err := rl.Allow(ctx, "k")
		test.NoError(t, err)
		test.True(t, decision.Allowed)

		must.SliceLen(t, 1, client.evalCalls)
		args := client.evalCalls[0].args
		// args: windowMS, limit, cost, member
		must.SliceLen(t, 4, args)
		test.EqOp(t, int64(3), args[1].(int64))    // limit == burstSize, not floored to 0
		test.EqOp(t, int64(6000), args[0].(int64)) // window == burst/rate = 3/0.5 = 6s
	})

	T.Run("with eval error", func(t *testing.T) {
		t.Parallel()

		ctx := t.Context()
		rl, client := buildTestRateLimiter(t)

		cmd := redis.NewCmd(ctx)
		cmd.SetErr(errors.New("redis error"))
		client.evalFunc = func(_ context.Context, _ string, _ []string, _ ...any) *redis.Cmd { return cmd }

		decision, err := rl.Allow(ctx, "test-key")
		test.Error(t, err)
		test.False(t, decision.Allowed)

		must.SliceLen(t, 1, client.evalCalls)
	})

	// Regression: the ZADD member must be unique per request. Keying solely on
	// the millisecond timestamp collapses every request within the same
	// millisecond into one ZSET entry (ZADD only updates the score of an
	// existing member), which silently bypasses the limit under load. A tight
	// loop spans far fewer distinct milliseconds than iterations, so the buggy
	// version produces duplicate members here and this test fails.
	T.Run("emits a unique ZADD member per request", func(t *testing.T) {
		t.Parallel()

		ctx := t.Context()
		rl, client := buildTestRateLimiter(t)

		cmd := redis.NewCmd(ctx)
		cmd.SetVal(scriptResult(1, 19, 0, 2000))
		client.evalFunc = func(_ context.Context, _ string, _ []string, _ ...any) *redis.Cmd { return cmd }

		const calls = 1000
		for range calls {
			decision, err := rl.Allow(ctx, "test-key")
			test.NoError(t, err)
			test.True(t, decision.Allowed)
		}

		must.SliceLen(t, calls, client.evalCalls)

		members := make(map[string]struct{}, calls)
		for _, c := range client.evalCalls {
			// args are: windowMS, limit, cost, member
			must.SliceLen(t, 4, c.args)
			member, ok := c.args[3].(string)
			must.True(t, ok)
			members[member] = struct{}{}
		}

		test.MapLen(t, calls, members)
	})
}

func TestRateLimiter_Allow_Decision(T *testing.T) {
	T.Parallel()

	now := time.Date(2026, time.March, 1, 12, 0, 0, 0, time.UTC)

	// build returns a limiter on a stopped clock whose script returns result.
	build := func(t *testing.T, result any) (*RateLimiter, *mockRedisClient) {
		t.Helper()

		limiter, client := buildTestRateLimiter(t)
		limiter.clock = &clockmock.ClockMock{NowFunc: func() time.Time { return now }}
		client.evalFunc = func(ctx context.Context, _ string, _ []string, _ ...any) *redis.Cmd {
			cmd := redis.NewCmd(ctx)
			cmd.SetVal(result)

			return cmd
		}

		return limiter, client
	}

	T.Run("a refusal is one Redis call that yields the whole decision", func(t *testing.T) {
		t.Parallel()

		limiter, client := build(t, scriptResult(0, 0, 1500, 2000))

		decision, err := limiter.Allow(t.Context(), "key")
		must.NoError(t, err)
		test.Eq(t, ratelimiting.Decision{
			Limit:      20,
			RetryAfter: 1500 * time.Millisecond,
			ResetAt:    now.Add(2 * time.Second),
		}, decision)
		test.SliceLen(t, 1, client.evalCalls)
	})

	T.Run("sends the cost, which is one by default", func(t *testing.T) {
		t.Parallel()

		limiter, client := build(t, scriptResult(1, 15, 0, 2000))

		_, err := limiter.Allow(t.Context(), "key")
		must.NoError(t, err)

		_, err = limiter.Allow(t.Context(), "key", ratelimiting.WithCost(5))
		must.NoError(t, err)

		must.SliceLen(t, 2, client.evalCalls)
		test.Eq(t, any(int64(1)), client.evalCalls[0].args[2])
		test.Eq(t, any(int64(5)), client.evalCalls[1].args[2])
	})

	T.Run("an invalid cost never reaches Redis", func(t *testing.T) {
		t.Parallel()

		limiter, client := build(t, scriptResult(1, 20, 0, 0))

		_, err := limiter.Allow(t.Context(), "key", ratelimiting.WithCost(0))
		must.ErrorIs(t, err, ratelimiting.ErrInvalidCost)
		test.SliceEmpty(t, client.evalCalls)
	})

	T.Run("a result of the wrong shape is an error", func(t *testing.T) {
		t.Parallel()

		limiter, _ := build(t, []any{int64(1)})

		decision, err := limiter.Allow(t.Context(), "key")
		must.Error(t, err)
		test.False(t, decision.Allowed)
	})
}

func TestRateLimiter_window(T *testing.T) {
	T.Parallel()

	for _, tc := range []struct {
		name           string
		requestsPerSec float64
		burstSize      int
		limit          int64
		windowMS       int64
	}{
		{name: "derives the window from the burst and the rate", requestsPerSec: 10, burstSize: 20, limit: 20, windowMS: 2000},
		{name: "keeps a sub-1 rate from flooring the limit to zero", requestsPerSec: 0.5, burstSize: 1, limit: 1, windowMS: 2000},
		{name: "substitutes a usable rate for a non-positive one", requestsPerSec: 0, burstSize: 3, limit: 3, windowMS: 3000},
	} {
		T.Run(tc.name, func(t *testing.T) {
			t.Parallel()

			limit, windowMS := (&RateLimiter{requestsPerSec: tc.requestsPerSec, burstSize: tc.burstSize}).window()
			test.EqOp(t, tc.limit, limit)
			test.EqOp(t, tc.windowMS, windowMS)
		})
	}
}

func Test_rateLimiter_Close(T *testing.T) {
	T.Parallel()

	T.Run("standard", func(t *testing.T) {
		t.Parallel()

		rl, client := buildTestRateLimiter(t)
		client.closeFunc = func() error { return nil }

		err := rl.Close()
		test.NoError(t, err)
		test.EqOp(t, 1, client.closeCalls)
	})

	T.Run("with close error", func(t *testing.T) {
		t.Parallel()

		rl, client := buildTestRateLimiter(t)
		client.closeFunc = func() error { return errors.New("close failed") }

		err := rl.Close()
		test.Error(t, err)
		test.EqOp(t, 1, client.closeCalls)
	})
}
