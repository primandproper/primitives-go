// Package distributedlockcfg selects and builds a distributedlock.Locker, or a
// ScopedLocker, from configuration: Redis, Postgres, memory, or noop.
//
// Only the Postgres provider needs the database.Client both constructors take;
// every other provider is passed nil. Ask cfg.RequiresDatabase rather than
// comparing Provider yourself — the comparison is against the normalized name,
// and a config spelling "POSTGRES" dispatched to the Postgres locker while
// skipping the database lookup that would have supplied it.
//
// The two constructors do not build the same thing from the same provider: the
// Postgres ScopedLocker is the native transaction-scoped implementation, which
// waits server-side and has no TTL, while Redis and memory get the generic
// scoped adapter wrapped around their Locker.
package distributedlockcfg

import (
	"context"
	"slices"
	"time"

	circuitbreakingcfg "github.com/primandproper/primitives-go/v3/circuitbreaking/config"
	"github.com/primandproper/primitives-go/v3/config"
	"github.com/primandproper/primitives-go/v3/config/cfgnorm"
	"github.com/primandproper/primitives-go/v3/database"
	"github.com/primandproper/primitives-go/v3/distributedlock"
	"github.com/primandproper/primitives-go/v3/distributedlock/memory"
	"github.com/primandproper/primitives-go/v3/distributedlock/noop"
	pglock "github.com/primandproper/primitives-go/v3/distributedlock/postgres"
	redislock "github.com/primandproper/primitives-go/v3/distributedlock/redis"
	"github.com/primandproper/primitives-go/v3/errors"

	validation "github.com/go-ozzo/ozzo-validation/v4"
)

const (
	// RedisProvider selects the redis-backed distributedlock.Locker implementation.
	RedisProvider = "redis"
	// PostgresProvider selects the postgres-backed distributedlock.Locker implementation.
	PostgresProvider = "postgres"
	// MemoryProvider selects the in-memory distributedlock.Locker implementation.
	MemoryProvider = "memory"
	// NoopProvider selects the no-op distributedlock.Locker implementation,
	// whose Acquire always succeeds. It must be chosen deliberately: an unset or
	// unrecognized provider is an error, because silently removing mutual
	// exclusion looks exactly like a system that never contends.
	NoopProvider = "noop"
)

// providers are every provider this package implements. The dispatch switches
// and ValidateWithContext all read it, so they cannot drift apart.
var providers = []string{RedisProvider, PostgresProvider, MemoryProvider, NoopProvider}

// knownProvider reports whether p names an implementation, ignoring case and
// surrounding space, exactly as the dispatch switches do.
func knownProvider(p string) bool {
	return slices.Contains(providers, cfgnorm.Provider(p))
}

// Config dispatches to a distributedlock provider implementation.
type Config struct {
	_              struct{}                  `json:"-"       yaml:"-"`
	Redis          *redislock.Config         `env:",init"    envPrefix:"REDIS_"            json:"redis,omitempty"               yaml:"redis,omitempty"`
	Postgres       *pglock.Config            `env:",init"    envPrefix:"POSTGRES_"         json:"postgres,omitempty"            yaml:"postgres,omitempty"`
	Provider       string                    `env:"PROVIDER" json:"provider,omitempty"     yaml:"provider,omitempty"`
	CircuitBreaker circuitbreakingcfg.Config `env:",init"    envPrefix:"CIRCUIT_BREAKING_" json:"circuitBreakerConfig,omitzero" yaml:"circuitBreakerConfig,omitempty"`
	// ScopedTTL is the TTL NewScopedLocker's redis and memory lockers acquire
	// with. The lock is not refreshed while fn runs unless
	// distributedlock.WithAutoRefresh is passed through WithScopedOptions, so
	// without that it must comfortably exceed fn's worst-case duration. Zero uses
	// distributedlock.DefaultScopedLockTTL. The postgres scoped locker has no
	// TTL and ignores it, as does NewLocker, whose callers pass one to Acquire.
	ScopedTTL config.Duration `env:"SCOPED_TTL" json:"scopedTTL,omitempty" yaml:"scopedTTL,omitempty"`
}

var _ validation.ValidatableWithContext = (*Config)(nil)

// WithDefaults returns a copy of cfg with every unset field given its default,
// its provider sub-configs' and circuit breaker's included. It never modifies
// cfg: a non-nil sub-config is copied before it is defaulted, so the caller's
// pointer is never written through.
func (cfg Config) WithDefaults() Config {
	if cfg.Redis != nil {
		redis := cfg.Redis.WithDefaults()
		cfg.Redis = &redis
	}

	if cfg.Postgres != nil {
		postgres := cfg.Postgres.WithDefaults()
		cfg.Postgres = &postgres
	}

	cfg.CircuitBreaker = cfg.CircuitBreaker.WithDefaults()

	if cfg.ScopedTTL == 0 {
		cfg.ScopedTTL = config.Duration(distributedlock.DefaultScopedLockTTL)
	}

	return cfg
}

// RequiresDatabase reports whether building a locker from cfg needs a
// database.Client. Only the postgres locker does; every other provider takes
// nil.
//
// It is a method rather than a comparison each caller writes out, because each
// caller that wrote it out wrote it against the raw Provider string: a config
// naming "POSTGRES" dispatched to the postgres locker and skipped the database
// lookup, then failed with ErrNilDatabaseClient on a container that had one
// registered all along.
func (cfg *Config) RequiresDatabase() bool {
	return cfg != nil && cfgnorm.Provider(cfg.Provider) == PostgresProvider
}

// ValidateWithContext validates a Config struct. Provider is required: the noop
// locker is reachable only by naming it.
//
// The sub-config for a provider that was not selected is skipped rather than
// merely unguarded: ozzo validates any non-nil pointer to a Validatable once a
// field's rules have run, and `env:",init"` leaves every sub-config non-nil. A
// validation.When guard alone stops the Required rule and nothing else, so Redis
// addresses were demanded of the memory and noop lockers. Skipping is also what
// keeps the rule independent of what a sub-config happens to hold: whether it is
// zero, allocated by env parsing, or filled in, an unselected provider's block
// is not this config's business.
//
// The selection is read normalized, matching dispatch: a "REDIS" that
// knownProvider accepts and NewLocker dispatches on would otherwise skip the
// very block it is about to use.
//
// It validates cfg with its defaults applied.
func (cfg *Config) ValidateWithContext(ctx context.Context) error {
	resolved := cfg.WithDefaults()
	provider := cfgnorm.Provider(resolved.Provider)

	return validation.ValidateStructWithContext(ctx, &resolved,
		validation.Field(&resolved.Provider, validation.Required, validation.By(func(any) error {
			if !knownProvider(resolved.Provider) {
				return errors.Wrapf(errors.ErrUnknownProvider, "distributedlock provider %q", resolved.Provider)
			}

			return nil
		})),
		validation.Field(&resolved.Redis, validation.Skip.When(provider != RedisProvider), validation.Required),
		validation.Field(&resolved.Postgres, validation.Skip.When(provider != PostgresProvider), validation.Required),
		validation.Field(&resolved.ScopedTTL, validation.Min(time.Millisecond)),
	)
}

// NewLocker constructs a distributedlock.Locker for the configured provider.
// The db argument is required only when Provider is PostgresProvider; pass nil
// otherwise. An unknown or empty provider is an error.
func NewLocker(
	ctx context.Context,
	cfg *Config,
	db database.Client,
	opts ...Option,
) (distributedlock.Locker, error) {
	o := newOptions(opts)
	logger, tracerProvider, metricsProvider := o.logger, o.tracerProvider, o.metricsProvider

	if cfg == nil {
		return nil, distributedlock.ErrNilConfig
	}

	// Checked before the rest of the config so an unrecognized provider reports
	// ErrUnknownProvider rather than a downstream consequence of it.
	if !knownProvider(cfg.Provider) {
		return nil, errors.Wrapf(errors.ErrUnknownProvider, "distributedlock provider %q", cfg.Provider)
	}

	// Everything below reads the defaulted copy; the caller's config, and the
	// sub-configs it points at, are never written.
	resolved := cfg.WithDefaults()

	if err := resolved.ValidateWithContext(ctx); err != nil {
		return nil, errors.Wrap(err, "validating distributedlock config")
	}

	circuitBreaker, err := circuitbreakingcfg.NewCircuitBreaker(ctx, &resolved.CircuitBreaker, circuitbreakingcfg.WithLogger(logger), circuitbreakingcfg.WithMetricsProvider(metricsProvider))
	if err != nil {
		return nil, errors.Wrap(err, "initializing distributedlock circuit breaker")
	}

	// Each provider is built into a variable and returned only once its error is
	// known to be nil. The provider constructors return their own concrete types,
	// so returning one straight from the constructor would convert a nil *Locker
	// into a non-nil distributedlock.Locker on the error path.
	switch cfgnorm.Provider(resolved.Provider) {
	case RedisProvider:
		l, lockerErr := redislock.NewRedisLocker(resolved.Redis, circuitBreaker,
			redislock.WithLogger(logger),
			redislock.WithTracerProvider(tracerProvider),
			redislock.WithMetricsProvider(metricsProvider))
		if lockerErr != nil {
			return nil, lockerErr
		}

		return l, nil
	case PostgresProvider:
		l, lockerErr := pglock.NewPostgresLocker(resolved.Postgres, db, circuitBreaker,
			pglock.WithLogger(logger),
			pglock.WithTracerProvider(tracerProvider),
			pglock.WithMetricsProvider(metricsProvider))
		if lockerErr != nil {
			return nil, lockerErr
		}

		return l, nil
	case MemoryProvider:
		l, lockerErr := memory.NewLocker(
			memory.WithLogger(logger),
			memory.WithTracerProvider(tracerProvider),
			memory.WithMetricsProvider(metricsProvider))
		if lockerErr != nil {
			return nil, lockerErr
		}

		return l, nil
	case NoopProvider:
		return noop.NewLocker(), nil
	default:
		return nil, errors.Wrapf(errors.ErrUnknownProvider, "distributedlock provider %q", cfg.Provider)
	}
}

// NewScopedLocker constructs a distributedlock.ScopedLocker for the configured
// provider. The postgres provider gets the native transaction-scoped
// implementation (server-side waiting, no TTL); redis and memory wrap their
// Locker in the generic scoped adapter, which holds the lock for at most
// cfg.ScopedTTL and takes anything else from WithScopedOptions. As with
// NewLocker, db is required only for PostgresProvider, and an unknown or empty
// provider is an error.
func NewScopedLocker(
	ctx context.Context,
	cfg *Config,
	db database.Client,
	opts ...Option,
) (distributedlock.ScopedLocker, error) {
	o := newOptions(opts)
	logger, tracerProvider, metricsProvider := o.logger, o.tracerProvider, o.metricsProvider

	if cfg == nil {
		return nil, distributedlock.ErrNilConfig
	}

	// Checked before the rest of the config so an unrecognized provider reports
	// ErrUnknownProvider rather than a downstream consequence of it.
	if !knownProvider(cfg.Provider) {
		return nil, errors.Wrapf(errors.ErrUnknownProvider, "distributedlock provider %q", cfg.Provider)
	}

	resolved := cfg.WithDefaults()

	if err := resolved.ValidateWithContext(ctx); err != nil {
		return nil, errors.Wrap(err, "validating distributedlock config")
	}

	switch cfgnorm.Provider(resolved.Provider) {
	case PostgresProvider:
		circuitBreaker, err := circuitbreakingcfg.NewCircuitBreaker(ctx, &resolved.CircuitBreaker, circuitbreakingcfg.WithLogger(logger), circuitbreakingcfg.WithMetricsProvider(metricsProvider))
		if err != nil {
			return nil, errors.Wrap(err, "initializing distributedlock circuit breaker")
		}

		// Built into a variable and returned only once its error is known to be
		// nil: NewPostgresScopedLocker returns *pglock.ScopedLocker, so returning
		// it straight through would convert a nil pointer into a non-nil
		// distributedlock.ScopedLocker on the error path.
		l, err := pglock.NewPostgresScopedLocker(resolved.Postgres, db, circuitBreaker,
			pglock.WithLogger(logger),
			pglock.WithTracerProvider(tracerProvider),
			pglock.WithMetricsProvider(metricsProvider))
		if err != nil {
			return nil, err
		}

		return l, nil
	case RedisProvider, MemoryProvider:
		locker, err := NewLocker(ctx, &resolved, db,
			WithLogger(logger),
			WithTracerProvider(tracerProvider),
			WithMetricsProvider(metricsProvider))
		if err != nil {
			return nil, err
		}

		scopedOpts := append([]distributedlock.ScopedOption{
			distributedlock.WithScopedLockTTL(resolved.ScopedTTL.Duration()),
			distributedlock.WithLogger(logger),
			distributedlock.WithTracerProvider(tracerProvider),
			distributedlock.WithMetricsProvider(metricsProvider),
		}, o.scoped...)

		scoped, scopedErr := distributedlock.NewScopedLocker(locker, scopedOpts...)
		if scopedErr != nil {
			return nil, scopedErr
		}

		return scoped, nil
	case NoopProvider:
		return noop.NewScopedLocker(), nil
	default:
		return nil, errors.Wrapf(errors.ErrUnknownProvider, "distributedlock provider %q", cfg.Provider)
	}
}
