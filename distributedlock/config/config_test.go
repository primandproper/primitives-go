package distributedlockcfg

import (
	"context"
	"database/sql"
	"errors"
	"fmt"
	"strconv"
	"strings"
	"testing"
	"testing/synctest"
	"time"

	circuitbreakingcfg "github.com/primandproper/primitives-go/v3/circuitbreaking/config"
	"github.com/primandproper/primitives-go/v3/config"
	"github.com/primandproper/primitives-go/v3/database"
	"github.com/primandproper/primitives-go/v3/database/dialect"
	"github.com/primandproper/primitives-go/v3/distributedlock"
	pglock "github.com/primandproper/primitives-go/v3/distributedlock/postgres"
	redislock "github.com/primandproper/primitives-go/v3/distributedlock/redis"
	"github.com/primandproper/primitives-go/v3/observability/metrics"
	metricsmock "github.com/primandproper/primitives-go/v3/observability/metrics/mock"

	"github.com/shoenig/test"
	"github.com/shoenig/test/must"
	"go.opentelemetry.io/otel/metric"
)

// stubDBClient is a minimal database.Client for constructing a postgres locker
// without requiring a real database connection. The locker constructor stores
// the client but does not use it until a lock is acquired.
type stubDBClient struct{}

func (c *stubDBClient) WriteDB() *sql.DB                  { return nil }
func (c *stubDBClient) ReadDB() *sql.DB                   { return nil }
func (c *stubDBClient) Reader() database.SQLQueryExecutor { return nil }
func (c *stubDBClient) Writer() database.SQLQueryExecutor { return nil }
func (c *stubDBClient) Dialect() dialect.Dialect          { return dialect.Postgres }
func (c *stubDBClient) Close() error                      { return nil }
func (c *stubDBClient) CurrentTime() time.Time            { return time.Now() }
func (c *stubDBClient) RollbackTransaction(_ context.Context, _ database.SQLQueryExecutorAndTransactionManager) {
}

func (c *stubDBClient) WithTransaction(_ context.Context, _ func(tx database.Tx) error, _ ...database.TxOption) error {
	return nil
}

func TestConfig_ValidateWithContext(T *testing.T) {
	T.Parallel()

	T.Run("redis provider", func(t *testing.T) {
		t.Parallel()
		cfg := &Config{
			Provider: RedisProvider,
			Redis: &redislock.Config{
				Addresses: []string{"localhost:6379"},
				KeyPrefix: "lock:",
			},
		}
		test.NoError(t, cfg.ValidateWithContext(t.Context()))
	})

	T.Run("postgres provider", func(t *testing.T) {
		t.Parallel()
		cfg := &Config{
			Provider: PostgresProvider,
			Postgres: &pglock.Config{},
		}
		test.NoError(t, cfg.ValidateWithContext(t.Context()))
	})

	T.Run("memory provider", func(t *testing.T) {
		t.Parallel()
		cfg := &Config{Provider: MemoryProvider}
		test.NoError(t, cfg.ValidateWithContext(t.Context()))
	})

	T.Run("noop provider", func(t *testing.T) {
		t.Parallel()
		cfg := &Config{Provider: NoopProvider}
		test.NoError(t, cfg.ValidateWithContext(t.Context()))
	})

	T.Run("redis without config", func(t *testing.T) {
		t.Parallel()
		cfg := &Config{Provider: RedisProvider}
		test.Error(t, cfg.ValidateWithContext(t.Context()))
	})

	T.Run("postgres without config", func(t *testing.T) {
		t.Parallel()
		cfg := &Config{Provider: PostgresProvider}
		test.Error(t, cfg.ValidateWithContext(t.Context()))
	})

	T.Run("invalid provider", func(t *testing.T) {
		t.Parallel()
		cfg := &Config{Provider: "made-up"}
		test.Error(t, cfg.ValidateWithContext(t.Context()))
	})

	T.Run("negative scoped TTL is invalid", func(t *testing.T) {
		t.Parallel()
		cfg := &Config{Provider: MemoryProvider, ScopedTTL: config.Duration(-time.Second)}
		test.ErrorContains(t, cfg.ValidateWithContext(t.Context()), "scopedTTL")
	})

	T.Run("empty provider is invalid", func(t *testing.T) {
		t.Parallel()
		cfg := &Config{}
		test.Error(t, cfg.ValidateWithContext(t.Context()))
	})
}

func TestNewLocker(T *testing.T) {
	T.Parallel()

	T.Run("nil config", func(t *testing.T) {
		t.Parallel()
		_, err := NewLocker(
			t.Context(),
			nil,
			nil,
		)
		test.ErrorIs(t, err, distributedlock.ErrNilConfig)
	})

	T.Run("memory provider returns a working locker", func(t *testing.T) {
		t.Parallel()
		l, err := NewLocker(
			t.Context(),
			&Config{Provider: MemoryProvider},
			nil,
		)
		must.NoError(t, err)
		must.NotNil(t, l)
		lock, err := l.Acquire(t.Context(), "k", time.Second)
		must.NoError(t, err)
		must.NoError(t, lock.Release(t.Context()))
	})

	T.Run("does not write to the config or its sub-configs", func(t *testing.T) {
		t.Parallel()

		newConfig := func() *Config {
			return &Config{
				Provider: PostgresProvider,
				Postgres: &pglock.Config{Namespace: 7},
				Redis:    &redislock.Config{Addresses: []string{"localhost:6379"}},
			}
		}
		cfg := newConfig()
		postgres := cfg.Postgres

		l, err := NewLocker(t.Context(), cfg, &stubDBClient{})
		must.NoError(t, err)
		must.NotNil(t, l)

		test.Eq(t, newConfig(), cfg)
		test.EqOp(t, time.Duration(0), postgres.ConnWaitTimeout.Duration())
	})

	T.Run("noop provider", func(t *testing.T) {
		t.Parallel()
		l, err := NewLocker(
			t.Context(),
			&Config{Provider: NoopProvider},
			nil,
		)
		must.NoError(t, err)
		must.NotNil(t, l)
	})

	T.Run("the noop provider returns the noop locker", func(t *testing.T) {
		t.Parallel()
		l, err := NewLocker(
			t.Context(),
			&Config{Provider: NoopProvider},
			nil,
		)
		must.NoError(t, err)
		must.NotNil(t, l)
	})

	// A locker whose Acquire always succeeds has to be asked for by name: an
	// unset or typo'd provider silently removes mutual exclusion everywhere.
	for _, provider := range []string{"unknown", "", "   "} {
		T.Run("rejects provider "+strconv.Quote(provider), func(t *testing.T) {
			t.Parallel()
			l, err := NewLocker(
				t.Context(),
				&Config{Provider: provider},
				nil,
			)
			test.Error(t, err)
			test.Nil(t, l)
		})
	}

	T.Run("redis provider", func(t *testing.T) {
		t.Parallel()
		l, err := NewLocker(
			t.Context(),
			&Config{
				Provider: RedisProvider,
				Redis: &redislock.Config{
					Addresses: []string{"localhost:6379"},
					KeyPrefix: "lock:",
				},
			},
			nil,
		)
		must.NoError(t, err)
		must.NotNil(t, l)
	})

	T.Run("postgres provider", func(t *testing.T) {
		t.Parallel()
		l, err := NewLocker(
			t.Context(),
			&Config{
				Provider: PostgresProvider,
				Postgres: &pglock.Config{},
			},
			&stubDBClient{},
		)
		must.NoError(t, err)
		must.NotNil(t, l)
	})

	T.Run("circuit breaker init failure", func(t *testing.T) {
		t.Parallel()

		cfg := &Config{
			Provider: MemoryProvider,
			CircuitBreaker: circuitbreakingcfg.Config{
				Name:                   "dlock-breaker",
				ErrorRate:              50,
				MinimumSampleThreshold: 10,
			},
		}

		mp := &metricsmock.ProviderMock{
			NewInt64CounterFunc: func(counterName string, _ ...metric.Int64CounterOption) (metrics.Int64Counter, error) {
				test.EqOp(t, circuitbreakingcfg.TrippedCounterName, counterName)
				return &metricsmock.Int64CounterMock{}, fmt.Errorf("counter init failure")
			},
		}

		l, err := NewLocker(
			t.Context(),
			cfg,
			nil,
			WithMetricsProvider(mp),
		)
		must.Error(t, err)
		test.Nil(t, l)
		test.StrContains(t, err.Error(), "distributedlock circuit breaker")

		test.SliceLen(t, 1, mp.NewInt64CounterCalls())
	})
}

func TestNewScopedLocker(T *testing.T) {
	T.Parallel()

	newScoped := func(t *testing.T, cfg *Config, db database.Client) (distributedlock.ScopedLocker, error) {
		t.Helper()

		return NewScopedLocker(t.Context(), cfg, db)
	}

	T.Run("nil config", func(t *testing.T) {
		t.Parallel()

		_, err := newScoped(t, nil, nil)
		test.ErrorIs(t, err, distributedlock.ErrNilConfig)
	})

	T.Run("memory provider returns a working scoped locker", func(t *testing.T) {
		t.Parallel()

		s, err := newScoped(t, &Config{Provider: MemoryProvider}, nil)
		must.NoError(t, err)
		must.NotNil(t, s)

		ran := false
		must.NoError(t, s.WithLock(t.Context(), "chore", func(context.Context) error {
			ran = true
			return nil
		}))
		test.True(t, ran)
	})

	T.Run("redis provider", func(t *testing.T) {
		t.Parallel()

		s, err := newScoped(t, &Config{
			Provider: RedisProvider,
			Redis: &redislock.Config{
				Addresses: []string{"localhost:6379"},
				KeyPrefix: "lock:",
			},
		}, nil)
		must.NoError(t, err)
		must.NotNil(t, s)
	})

	T.Run("postgres provider gets the native transaction-scoped implementation", func(t *testing.T) {
		t.Parallel()

		s, err := newScoped(t, &Config{
			Provider: PostgresProvider,
			Postgres: &pglock.Config{},
		}, &stubDBClient{})
		must.NoError(t, err)
		must.NotNil(t, s)
	})

	T.Run("postgres provider without a database client", func(t *testing.T) {
		t.Parallel()

		_, err := newScoped(t, &Config{
			Provider: PostgresProvider,
			Postgres: &pglock.Config{},
		}, nil)
		test.ErrorIs(t, err, distributedlock.ErrNilDatabaseClient)
	})

	T.Run("redis provider with no config fails through NewLocker", func(t *testing.T) {
		t.Parallel()

		_, err := newScoped(t, &Config{Provider: RedisProvider}, nil)
		test.Error(t, err)
	})

	T.Run("the noop provider still runs fn", func(t *testing.T) {
		t.Parallel()

		s, err := newScoped(t, &Config{Provider: NoopProvider}, nil)
		must.NoError(t, err)
		must.NotNil(t, s)

		// Selected deliberately, the noop locker still runs fn, so a deployment
		// with nothing to coordinate with is not silently skipping work.
		ran := false
		must.NoError(t, s.WithLock(t.Context(), "chore", func(context.Context) error {
			ran = true
			return nil
		}))
		test.True(t, ran)
	})

	// Mutual exclusion vanishing because of a typo is the failure this guards.
	for _, provider := range []string{"unknown", "", "   "} {
		T.Run("rejects provider "+strconv.Quote(provider), func(t *testing.T) {
			t.Parallel()

			s, err := newScoped(t, &Config{Provider: provider}, nil)
			test.Error(t, err)
			test.Nil(t, s)
		})
	}

	T.Run("circuit breaker init failure on the postgres path", func(t *testing.T) {
		t.Parallel()

		cfg := &Config{
			Provider: PostgresProvider,
			Postgres: &pglock.Config{},
			CircuitBreaker: circuitbreakingcfg.Config{
				Name:                   "dlock-scoped-breaker",
				ErrorRate:              50,
				MinimumSampleThreshold: 10,
			},
		}

		mp := &metricsmock.ProviderMock{
			NewInt64CounterFunc: func(counterName string, _ ...metric.Int64CounterOption) (metrics.Int64Counter, error) {
				test.EqOp(t, circuitbreakingcfg.TrippedCounterName, counterName)
				return &metricsmock.Int64CounterMock{}, fmt.Errorf("counter init failure")
			},
		}

		s, err := NewScopedLocker(t.Context(), cfg, &stubDBClient{}, WithMetricsProvider(mp))
		must.Error(t, err)
		test.Nil(t, s)
		test.StrContains(t, err.Error(), "distributedlock circuit breaker")
	})
}

// TestNewScopedLocker_scopedTTL drives the memory provider in a synctest bubble,
// where its expiry runs on the bubble's clock, so a hold longer than the default
// TTL costs no real time.
func TestNewScopedLocker_scopedTTL(T *testing.T) {
	T.Parallel()

	// hold runs a chore of the given length under a locker built from cfg. It
	// reports whether a second caller got the lock just before the chore ended,
	// and what WithLock returned. The locker is built outside the bubble because
	// its circuit breaker starts goroutines that never exit.
	hold := func(t *testing.T, cfg *Config, length time.Duration, opts ...Option) (stolen bool, err error) {
		t.Helper()

		s, buildErr := NewScopedLocker(t.Context(), cfg, nil, opts...)
		must.NoError(t, buildErr)

		synctest.Test(t, func(t *testing.T) {
			err = s.WithLock(t.Context(), "chore", func(ctx context.Context) error {
				time.Sleep(length)

				var tryErr error
				stolen, tryErr = s.TryWithLock(ctx, "chore", func(context.Context) error { return nil })

				return tryErr
			})
		})

		return stolen, err
	}

	T.Run("the default lapses under a 45 second chore", func(t *testing.T) {
		t.Parallel()

		stolen, err := hold(t, &Config{Provider: MemoryProvider}, 45*time.Second)
		test.True(t, stolen)
		test.ErrorIs(t, err, distributedlock.ErrLockNotHeld)
	})

	T.Run("ScopedTTL holds the lock past 30 seconds", func(t *testing.T) {
		t.Parallel()

		cfg := &Config{Provider: MemoryProvider, ScopedTTL: config.Duration(2 * time.Minute)}

		stolen, err := hold(t, cfg, 45*time.Second)
		test.False(t, stolen)
		test.NoError(t, err)
	})

	T.Run("WithScopedOptions overrides ScopedTTL", func(t *testing.T) {
		t.Parallel()

		cfg := &Config{Provider: MemoryProvider, ScopedTTL: config.Duration(time.Second)}

		stolen, err := hold(t, cfg, 45*time.Second,
			WithScopedOptions(distributedlock.WithScopedLockTTL(2*time.Minute)))
		test.False(t, stolen)
		test.NoError(t, err)
	})
}

// TestNewLocker_nilInterfaceOnError guards the narrowing from a provider's own
// concrete type back to distributedlock.Locker. Returning a constructor's result
// straight through — `return memory.NewLocker(...)` — converts a nil
// *memory.Locker into a non-nil distributedlock.Locker, so a caller that checks
// the returned interface against nil gets a value that panics on first use. The
// error is correct either way, which is what makes this invisible without a
// test.
//
// The assertion has to be `l == nil` rather than test.Nil: test.Nil falls back
// to reflect.Value.IsNil for pointer kinds, which reports a nil pointer boxed in
// a non-nil interface as nil, and so passes against the very bug under test.
func TestNewLocker_nilInterfaceOnError(T *testing.T) {
	T.Parallel()

	T.Run("memory provider", func(t *testing.T) {
		t.Parallel()

		// The circuit breaker is built before the provider and registers a
		// counter of its own, so failing every counter would stop ahead of the
		// locker at this package's own explicit `return nil, err`. Only the
		// locker's counters fail, which puts the failure inside memory.NewLocker
		// where the narrowing happens.
		noop := metrics.EnsureMetricsProvider(nil)
		mp := &metricsmock.ProviderMock{
			NewInt64CounterFunc: func(name string, opts ...metric.Int64CounterOption) (metrics.Int64Counter, error) {
				if strings.Contains(name, "circuit_breaker") {
					return noop.NewInt64Counter(name, opts...)
				}

				return nil, errors.New("counter init failure")
			},
		}

		l, err := NewLocker(t.Context(), &Config{Provider: MemoryProvider}, nil, WithMetricsProvider(mp))
		must.Error(t, err)
		test.True(t, l == nil, test.Sprintf("expected a nil distributedlock.Locker, got a non-nil interface holding %T", l))
	})
}

func TestConfig_WithDefaults(T *testing.T) {
	T.Parallel()

	T.Run("defaults present sub-configs and the circuit breaker", func(t *testing.T) {
		t.Parallel()

		cfg := Config{
			Redis:    &redislock.Config{},
			Postgres: &pglock.Config{},
		}.WithDefaults()

		test.EqOp(t, redislock.DefaultKeyPrefix, cfg.Redis.KeyPrefix)
		test.EqOp(t, pglock.DefaultConnWaitTimeout, cfg.Postgres.ConnWaitTimeout.Duration())
		test.EqOp(t, circuitbreakingcfg.DefaultName, cfg.CircuitBreaker.Name)
		test.EqOp(t, distributedlock.DefaultScopedLockTTL, cfg.ScopedTTL.Duration())
	})

	T.Run("keeps a configured scoped TTL", func(t *testing.T) {
		t.Parallel()

		cfg := Config{ScopedTTL: config.Duration(2 * time.Minute)}.WithDefaults()

		test.EqOp(t, 2*time.Minute, cfg.ScopedTTL.Duration())
	})

	T.Run("leaves absent sub-configs absent", func(t *testing.T) {
		t.Parallel()

		cfg := Config{}.WithDefaults()

		test.Nil(t, cfg.Redis)
		test.Nil(t, cfg.Postgres)
	})

	T.Run("never writes through the caller's pointers", func(t *testing.T) {
		t.Parallel()

		redis := &redislock.Config{}
		postgres := &pglock.Config{}
		cfg := Config{Redis: redis, Postgres: postgres}

		resolved := cfg.WithDefaults()

		test.Eq(t, &redislock.Config{}, redis)
		test.Eq(t, &pglock.Config{}, postgres)
		test.True(t, resolved.Redis != redis)
		test.True(t, resolved.Postgres != postgres)
		test.Eq(t, circuitbreakingcfg.Config{}, cfg.CircuitBreaker)
	})
}
