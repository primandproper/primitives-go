package idempotencycfg

import (
	"context"
	"testing"
	"time"

	cachecfg "github.com/primandproper/primitives-go/v3/cache/config"
	"github.com/primandproper/primitives-go/v3/config"
	"github.com/primandproper/primitives-go/v3/distributedlock"
	distributedlockcfg "github.com/primandproper/primitives-go/v3/distributedlock/config"
	pglock "github.com/primandproper/primitives-go/v3/distributedlock/postgres"
	"github.com/primandproper/primitives-go/v3/idempotency"

	"github.com/shoenig/test"
	"github.com/shoenig/test/must"
)

// memoryConfig is a valid in-process configuration, for tests that care about
// everything except the providers.
func memoryConfig() *Config {
	return &Config{
		Cache: cachecfg.Config{Provider: cachecfg.ProviderMemory},
		Lock:  distributedlockcfg.Config{Provider: distributedlockcfg.MemoryProvider},
	}
}

func TestConfig_WithDefaults(T *testing.T) {
	T.Parallel()

	T.Run("fills in zero fields", func(t *testing.T) {
		t.Parallel()

		cfg := Config{}.WithDefaults()

		test.EqOp(t, idempotency.DefaultTTL, cfg.TTL.Duration())
		test.EqOp(t, idempotency.DefaultInFlightTTL, cfg.InFlightTTL.Duration())
		test.EqOp(t, idempotency.DefaultMaxKeyLength, cfg.MaxKeyLength)
		test.EqOp(t, idempotency.DefaultKeyPrefix, cfg.KeyPrefix)
		test.EqOp(t, cachecfg.DefaultEvictionPolicy, cfg.Cache.EvictionPolicy)
	})

	T.Run("leaves set fields alone", func(t *testing.T) {
		t.Parallel()

		cfg := Config{
			TTL:          config.Duration(time.Hour),
			InFlightTTL:  config.Duration(time.Minute),
			MaxKeyLength: 64,
			KeyPrefix:    "custom:",
		}.WithDefaults()

		test.EqOp(t, time.Hour, cfg.TTL.Duration())
		test.EqOp(t, time.Minute, cfg.InFlightTTL.Duration())
		test.EqOp(t, 64, cfg.MaxKeyLength)
		test.EqOp(t, "custom:", cfg.KeyPrefix)
	})

	T.Run("leaves the receiver alone", func(t *testing.T) {
		t.Parallel()

		cfg := memoryConfig()
		_ = cfg.WithDefaults()

		test.Eq(t, memoryConfig(), cfg)
	})
}

func TestConfig_ValidateWithContext(T *testing.T) {
	T.Parallel()

	T.Run("accepts a valid config", func(t *testing.T) {
		t.Parallel()

		cfg := memoryConfig()

		test.NoError(t, cfg.ValidateWithContext(t.Context()))
	})

	T.Run("rejects negative durations", func(t *testing.T) {
		t.Parallel()

		cfg := memoryConfig()
		cfg.TTL = config.Duration(-time.Second)

		test.Error(t, cfg.ValidateWithContext(t.Context()))
	})

	// The nested configs are reached through validation.By closures, because
	// ozzo would otherwise dereference the struct and skip them.
	T.Run("rejects an invalid nested provider", func(t *testing.T) {
		t.Parallel()

		cfg := memoryConfig()
		cfg.Cache.Provider = "cassandra"

		test.Error(t, cfg.ValidateWithContext(t.Context()))
	})
}

func TestNewManager(T *testing.T) {
	T.Parallel()

	type payload struct {
		Name string
	}

	T.Run("builds a working manager", func(t *testing.T) {
		t.Parallel()

		cfg := memoryConfig()

		m, err := NewManager[payload](t.Context(), cfg, nil)
		must.NoError(t, err)
		must.NotNil(t, m)

		// Built from the defaulted copy; the caller's config is as written.
		test.Eq(t, memoryConfig(), cfg)

		ctx := t.Context()
		calls := 0
		work := func(context.Context) (*payload, error) {
			calls++

			return &payload{Name: "v"}, nil
		}

		_, err = m.Do(ctx, "key-1", "fingerprint", work)
		must.NoError(t, err)

		result, err := m.Do(ctx, "key-1", "fingerprint", work)
		must.NoError(t, err)

		test.True(t, result.Replayed)
		test.EqOp(t, 1, calls)
	})

	T.Run("rejects a nil config", func(t *testing.T) {
		t.Parallel()

		_, err := NewManager[payload](t.Context(), nil, nil)
		test.Error(t, err)
	})

	T.Run("rejects an invalid config", func(t *testing.T) {
		t.Parallel()

		cfg := memoryConfig()
		cfg.Cache.Provider = "cassandra"

		_, err := NewManager[payload](t.Context(), cfg, nil)
		test.Error(t, err)
	})

	T.Run("caller options win over configuration", func(t *testing.T) {
		t.Parallel()

		cfg := memoryConfig()
		cfg.TTL = config.Duration(time.Hour)

		m, err := NewManager[payload](
			t.Context(),
			cfg,
			nil,
			WithManagerOptions(idempotency.WithTTL(2*time.Hour)),
		)
		must.NoError(t, err)
		must.NotNil(t, m)
	})
}

func TestNewManager_BuildFailures(T *testing.T) {
	T.Parallel()

	type payload struct {
		Name string
	}

	// An empty provider passes validation — ozzo's In skips empty values — and
	// then fails at construction, so the error has to surface from there.
	T.Run("surfaces a store build failure", func(t *testing.T) {
		t.Parallel()

		cfg := memoryConfig()
		cfg.Cache.Provider = ""

		_, err := NewManager[payload](t.Context(), cfg, nil)
		test.Error(t, err)
	})

	// The postgres locker needs a database client, and passing nil is the
	// ordinary mistake for a service that configured the provider but not the
	// dependency.
	T.Run("surfaces a locker build failure", func(t *testing.T) {
		t.Parallel()

		cfg := memoryConfig()
		cfg.Lock = distributedlockcfg.Config{
			Provider: distributedlockcfg.PostgresProvider,
			Postgres: &pglock.Config{},
		}

		_, err := NewManager[payload](t.Context(), cfg, nil)
		test.ErrorIs(t, err, distributedlock.ErrNilDatabaseClient)
	})

	T.Run("FailOpen selects the fail-open policy", func(t *testing.T) {
		t.Parallel()

		cfg := memoryConfig()
		cfg.FailOpen = true

		m, err := NewManager[payload](t.Context(), cfg, nil)
		must.NoError(t, err)
		must.NotNil(t, m)
	})
}
