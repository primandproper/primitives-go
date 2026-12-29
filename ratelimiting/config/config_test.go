package ratelimitingcfg

import (
	"context"
	"testing"

	"github.com/primandproper/primitives-go/v3/errors"
	"github.com/primandproper/primitives-go/v3/ratelimiting"
	redisrl "github.com/primandproper/primitives-go/v3/ratelimiting/redis"

	"github.com/shoenig/test"
	"github.com/shoenig/test/must"
)

func TestConfig_WithDefaults(T *testing.T) {
	T.Parallel()

	T.Run("sets defaults for zero values", func(t *testing.T) {
		t.Parallel()

		cfg := Config{}.WithDefaults()

		test.EqOp(t, 10.0, cfg.RequestsPerSec)
		test.EqOp(t, 20, cfg.BurstSize)
		test.EqOp(t, ratelimiting.DefaultMaxLimiters, cfg.MaxLimiters)
	})

	T.Run("preserves non-zero values", func(t *testing.T) {
		t.Parallel()

		cfg := Config{
			RequestsPerSec: 5.0,
			BurstSize:      10,
			MaxLimiters:    -1,
		}.WithDefaults()

		test.EqOp(t, 5.0, cfg.RequestsPerSec)
		test.EqOp(t, 10, cfg.BurstSize)
		test.EqOp(t, -1, cfg.MaxLimiters)
	})

	T.Run("names the redis limiter after the limiter", func(t *testing.T) {
		t.Parallel()

		test.EqOp(t, "login", Config{Name: "login"}.WithDefaults().Redis.Name)
	})

	T.Run("leaves the receiver alone", func(t *testing.T) {
		t.Parallel()

		cfg := Config{Name: "test", Provider: ProviderMemory}
		_ = cfg.WithDefaults()

		test.Eq(t, Config{Name: "test", Provider: ProviderMemory}, cfg)
	})
}

func TestNewRateLimiter(T *testing.T) {
	T.Parallel()

	T.Run("nil config is an error", func(t *testing.T) {
		t.Parallel()

		limiter, err := NewRateLimiter(context.Background(), nil)
		test.ErrorIs(t, err, errors.ErrNilInputParameter)
		test.Nil(t, limiter)
	})

	// The whole point of the change: an unset provider no longer silently
	// yields a limiter that never limits.
	T.Run("empty provider is an error", func(t *testing.T) {
		t.Parallel()

		limiter, err := NewRateLimiter(context.Background(), &Config{Name: "test", Provider: ""})
		must.Error(t, err)
		test.Nil(t, limiter)
	})

	T.Run("leaves the config alone", func(t *testing.T) {
		t.Parallel()

		cfg := &Config{Name: "test", Provider: ProviderMemory}

		limiter, err := NewRateLimiter(t.Context(), cfg)
		must.NoError(t, err)
		must.NotNil(t, limiter)
		t.Cleanup(func() { _ = limiter.Close() })

		test.Eq(t, &Config{Name: "test", Provider: ProviderMemory}, cfg)
	})

	T.Run("noop provider returns noop", func(t *testing.T) {
		t.Parallel()

		cfg := &Config{Name: "test", Provider: ProviderNoop}
		limiter, err := NewRateLimiter(context.Background(), cfg)
		must.NoError(t, err)
		must.NotNil(t, limiter)

		decision, err := limiter.Allow(context.Background(), "x")
		must.NoError(t, err)
		test.True(t, decision.Allowed)
	})

	T.Run("memory provider returns in-memory limiter", func(t *testing.T) {
		t.Parallel()

		cfg := &Config{
			Name:           "test",
			Provider:       ProviderMemory,
			RequestsPerSec: 1,
			BurstSize:      1,
		}
		limiter, err := NewRateLimiter(context.Background(), cfg)
		must.NoError(t, err)
		must.NotNil(t, limiter)

		t.Cleanup(func() { must.NoError(t, limiter.Close()) })

		decision, err := limiter.Allow(context.Background(), "x")
		must.NoError(t, err)
		test.True(t, decision.Allowed)

		decision, err = limiter.Allow(context.Background(), "x")
		must.NoError(t, err)
		test.False(t, decision.Allowed)
	})

	// MaxLimiters reaches the memory provider, which is only observable through
	// what the bound does: a key evicted to make room is handed a fresh bucket,
	// so the refusal it was sitting on is forgiven. The rate is slow enough that
	// no bucket refills on its own during the test, and the window long enough
	// that nothing goes idle.
	T.Run("memory provider honors the limiter bound", func(t *testing.T) {
		t.Parallel()

		ctx := context.Background()

		cfg := &Config{
			Name:           "test",
			Provider:       ProviderMemory,
			RequestsPerSec: 0.001,
			BurstSize:      1,
			MaxLimiters:    2,
		}
		limiter, err := NewRateLimiter(ctx, cfg)
		must.NoError(t, err)
		must.NotNil(t, limiter)

		t.Cleanup(func() { must.NoError(t, limiter.Close()) })

		decision, err := limiter.Allow(ctx, "first")
		must.NoError(t, err)
		must.True(t, decision.Allowed)

		decision, err = limiter.Allow(ctx, "first")
		must.NoError(t, err)
		must.False(t, decision.Allowed)

		// Two more keys, the second of which crosses the bound and drops the
		// least recently seen — "first".
		for _, key := range []string{"second", "third"} {
			_, err = limiter.Allow(ctx, key)
			must.NoError(t, err)
		}

		decision, err = limiter.Allow(ctx, "first")
		must.NoError(t, err)
		test.True(t, decision.Allowed, test.Sprint("the bound did not evict the least recently seen key"))
	})

	T.Run("redis provider returns redis limiter", func(t *testing.T) {
		t.Parallel()

		cfg := &Config{
			Name:           "test",
			Provider:       ProviderRedis,
			Redis:          redisrl.Config{Addresses: []string{"127.0.0.1:6379"}},
			RequestsPerSec: 1,
			BurstSize:      1,
		}
		limiter, err := NewRateLimiter(context.Background(), cfg)
		must.NoError(t, err)
		test.NotNil(t, limiter)
	})

	T.Run("unknown provider returns ErrUnknownProvider", func(t *testing.T) {
		t.Parallel()

		cfg := &Config{Name: "test", Provider: "unknown"}
		limiter, err := NewRateLimiter(context.Background(), cfg)
		must.Error(t, err)
		test.Nil(t, limiter)
	})

	// Validation is wired in now, so a negative rate — which would reject every
	// request — is caught at construction instead of at the first Allow.
	T.Run("rejects a negative rate", func(t *testing.T) {
		t.Parallel()

		cfg := &Config{Name: "test", Provider: ProviderMemory, RequestsPerSec: -1, BurstSize: 1}
		limiter, err := NewRateLimiter(context.Background(), cfg)
		must.Error(t, err)
		test.Nil(t, limiter)
	})
}

func TestConfig_ValidateWithContext(T *testing.T) {
	T.Parallel()

	T.Run("valid config", func(t *testing.T) {
		t.Parallel()

		ctx := context.Background()
		cfg := &Config{
			Name:           "test",
			Provider:       ProviderMemory,
			RequestsPerSec: 1.0,
			BurstSize:      1,
		}

		err := cfg.ValidateWithContext(ctx)
		must.NoError(t, err)
	})

	T.Run("only a name and a provider", func(t *testing.T) {
		t.Parallel()

		must.NoError(t, (&Config{Name: "test", Provider: ProviderMemory}).ValidateWithContext(t.Context()))
	})

	for _, provider := range providers {
		T.Run("missing name with the "+provider+" provider", func(t *testing.T) {
			t.Parallel()

			cfg := &Config{Provider: provider}

			must.ErrorContains(t, cfg.ValidateWithContext(t.Context()), "name")
		})
	}

	T.Run("invalid name", func(t *testing.T) {
		t.Parallel()

		cfg := &Config{Name: "login:ip", Provider: ProviderMemory}

		must.ErrorContains(t, cfg.ValidateWithContext(t.Context()), "name")
	})

	T.Run("a redis name matching the name", func(t *testing.T) {
		t.Parallel()

		cfg := &Config{Name: "login", Provider: ProviderRedis, Redis: redisrl.Config{Name: "login"}}

		must.NoError(t, cfg.ValidateWithContext(t.Context()))
	})

	T.Run("a redis name differing from the name", func(t *testing.T) {
		t.Parallel()

		cfg := &Config{Name: "login", Provider: ProviderRedis, Redis: redisrl.Config{Name: "api"}}

		must.ErrorContains(t, cfg.ValidateWithContext(t.Context()), "differs")
	})

	T.Run("missing provider", func(t *testing.T) {
		t.Parallel()

		cfg := &Config{Name: "test", RequestsPerSec: 1.0, BurstSize: 1}

		err := cfg.ValidateWithContext(context.Background())
		must.Error(t, err)
	})

	T.Run("invalid RequestsPerSec", func(t *testing.T) {
		t.Parallel()

		ctx := context.Background()
		cfg := &Config{
			Name:           "test",
			Provider:       ProviderMemory,
			RequestsPerSec: -1,
			BurstSize:      1,
		}

		err := cfg.ValidateWithContext(ctx)
		must.Error(t, err)
	})

	T.Run("invalid BurstSize", func(t *testing.T) {
		t.Parallel()

		ctx := context.Background()
		cfg := &Config{
			Name:           "test",
			Provider:       ProviderMemory,
			RequestsPerSec: 1.0,
			BurstSize:      -1,
		}

		err := cfg.ValidateWithContext(ctx)
		must.Error(t, err)
	})
}
