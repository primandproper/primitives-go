// Package cachecfg selects and builds a cache.Cache[T] from configuration:
// either the in-process memory cache or Redis.
//
// There is deliberately no default provider. Whether a cache lives in this
// process or in Redis is a fact about a deployment rather than something a
// library can pick, so an unset Provider fails validation instead of quietly
// becoming a memory cache. Several fields — MaxEntries, EvictionPolicy,
// JanitorInterval — are read only by the memory provider, which is the only one
// holding entries in this process's heap.
package cachecfg

import (
	"context"
	"slices"
	"time"

	"github.com/primandproper/primitives-go/v3/cache"
	"github.com/primandproper/primitives-go/v3/cache/memory"
	"github.com/primandproper/primitives-go/v3/cache/redis"
	circuitbreakingcfg "github.com/primandproper/primitives-go/v3/circuitbreaking/config"
	"github.com/primandproper/primitives-go/v3/config"
	"github.com/primandproper/primitives-go/v3/config/cfgnorm"
	"github.com/primandproper/primitives-go/v3/errors"
	"github.com/primandproper/primitives-go/v3/pointer"

	validation "github.com/go-ozzo/ozzo-validation/v4"
)

const (
	// DefaultEvictionPolicy is the EvictionPolicy of a config that names none.
	DefaultEvictionPolicy = "least_recently_used"
	// DefaultExpiry is the Expiry of a config that leaves it unset.
	DefaultExpiry = time.Hour
	// DefaultJanitorInterval is the JanitorInterval of a config that leaves it
	// unset.
	DefaultJanitorInterval = 5 * time.Minute
)

const (
	// ProviderMemory is the memory provider.
	ProviderMemory = "memory"
	// ProviderRedis is the redis provider.
	ProviderRedis = "redis"
)

type (
	// Config is the configuration for the cache.
	Config struct {
		Redis *redis.Config `env:",init" envPrefix:"REDIS_" json:"redis,omitempty" yaml:"redis,omitempty"`
		// Expiry is the default expiry for writes that don't specify one via
		// cache.WithExpiry. Unset, it is DefaultExpiry; set to zero or less,
		// entries never expire by default. It is a pointer so that the two can
		// be told apart: EXPIRY=0 is a deployment asking for no expiry, and an
		// absent EXPIRY is one asking for the default.
		Expiry *config.Duration `env:"EXPIRY" json:"expiry,omitempty" yaml:"expiry,omitempty"`
		// JanitorInterval is how often the memory provider sweeps expired
		// entries. It is ignored by every other provider, which expire entries
		// in the backing store rather than in this process. Unset, it is
		// DefaultJanitorInterval. Set to zero or less, it disables the sweep,
		// leaving the memory provider's lazy eviction as the only reclaim path —
		// see memory.WithJanitor for why that is rarely what a long-lived cache
		// wants. It is a pointer for the reason Expiry is.
		JanitorInterval *config.Duration `env:"JANITOR_INTERVAL" json:"janitorInterval,omitempty" yaml:"janitorInterval,omitempty"`
		Provider        string           `env:"PROVIDER"         json:"provider,omitempty"        yaml:"provider,omitempty"`
		// EvictionPolicy names which entry the memory provider drops once
		// MaxEntries is reached: "least_recently_used" (alias "lru") or
		// "oldest_written" (alias "fifo"). It defaults to DefaultEvictionPolicy,
		// and is read only when MaxEntries is positive, so the default costs an
		// unbounded cache nothing.
		EvictionPolicy string                    `env:"EVICTION_POLICY" json:"evictionPolicy,omitempty" yaml:"evictionPolicy,omitempty"`
		CircuitBreaker circuitbreakingcfg.Config `env:",init"           envPrefix:"CIRCUIT_BREAKING_"   json:"circuitBreakerConfig,omitzero" yaml:"circuitBreakerConfig,omitempty"`
		// MaxEntries bounds how many entries the memory provider holds,
		// dropping one per EvictionPolicy whenever a write would exceed it. It
		// is ignored by every other provider, which bound their own storage.
		// A non-positive value leaves the cache bounded only by expiry — see
		// memory.WithMaxEntries for when that is not enough.
		MaxEntries int `env:"MAX_ENTRIES" json:"maxEntries,omitempty" yaml:"maxEntries,omitempty"`
	}
)

// providers are every provider this package implements. Validation and NewCache
// both read it. The empty string is absent deliberately: a cache is either in
// this process or in Redis, and which one is not a question the library can
// answer for a deployment.
var providers = []string{ProviderMemory, ProviderRedis}

var _ validation.ValidatableWithContext = (*Config)(nil)

// WithDefaults returns a copy of cfg with every unset field given its default,
// its circuit breaker's included. It never modifies cfg, and the copy shares no
// pointer with it that it has written through.
//
// The defaults hold however the config was built — from the environment, from
// a file, or by hand — which is the point: they used to live in struct
// tags, so a hand-built &Config{Provider: "memory"} got a cache whose entries
// never expired and were never swept.
func (cfg Config) WithDefaults() Config {
	if cfg.EvictionPolicy == "" {
		cfg.EvictionPolicy = DefaultEvictionPolicy
	}

	if cfg.Expiry == nil {
		cfg.Expiry = pointer.To(config.Duration(DefaultExpiry))
	}

	if cfg.JanitorInterval == nil {
		cfg.JanitorInterval = pointer.To(config.Duration(DefaultJanitorInterval))
	}

	cfg.CircuitBreaker = cfg.CircuitBreaker.WithDefaults()

	return cfg
}

// ValidateWithContext validates cfg with its defaults applied.
//
// The sub-config for a provider that was not selected is skipped rather than
// merely unguarded: ozzo validates any non-nil pointer to a Validatable once a
// field's rules have run, and `env:",init"` leaves every sub-config non-nil. A
// validation.When guard alone stops the Required rule and nothing else, so
// Redis' own rules were enforced and the memory provider could not load.
func (cfg *Config) ValidateWithContext(ctx context.Context) error {
	resolved := cfg.WithDefaults()

	return resolved.validate(ctx)
}

// validate checks a config whose defaults have already been applied.
func (cfg *Config) validate(ctx context.Context) error {
	provider := cfgnorm.Provider(cfg.Provider)

	return validation.ValidateStructWithContext(ctx, cfg,
		// Required as well as known: an unset provider was accepted here and
		// then refused by NewCache, so the one config that could not work was
		// also the one validation had nothing to say about.
		validation.Field(&cfg.Provider, validation.Required, validation.By(func(any) error {
			// Checked normalized, matching dispatch: validating the raw string
			// rejected "Redis" and " redis " while NewCache built them.
			if !slices.Contains(providers, provider) {
				return errors.Wrapf(errors.ErrUnknownProvider, "cache provider %q", cfg.Provider)
			}

			return nil
		})),
		validation.Field(&cfg.Redis, validation.Skip.When(provider != ProviderRedis), validation.Required),
		validation.Field(&cfg.EvictionPolicy,
			validation.Skip.When(provider != ProviderMemory || cfg.MaxEntries <= 0),
			validation.By(validEvictionPolicy)),
	)
}

// validEvictionPolicy reports whether the configured policy names one the
// memory provider implements, so a typo fails validation rather than
// construction. The check is skipped for a cache that will not be bounded,
// which is why the field's default costs an unbounded cache nothing.
func validEvictionPolicy(value any) error {
	name, ok := value.(string)
	if !ok {
		return errors.Newf("expected a string eviction policy, got %T", value)
	}

	_, err := memory.ParseEvictionPolicy(name)

	return err
}

// NewCache provides a Cache.
//
// ctx bounds construction only. The memory provider's sweep keeps running after
// it ends, and stops when the cache is closed, so a caller done with a cache
// must Close it.
//
// Each provider is built into a variable and returned only once its error is
// known to be nil, rather than returned straight from the constructor. The
// provider constructors return their own concrete types, so `return
// memory.NewInMemoryCache[T](...)` would convert a nil *memory.Cache[T] into a
// non-nil cache.Cache[T] on the error path, and a caller testing the returned
// interface against nil would find a cache that panics on first use.
func NewCache[T any](ctx context.Context, cfg *Config, opts ...Option) (cache.Cache[T], error) {
	o := newOptions(opts)

	if cfg == nil {
		return nil, errors.ErrNilInputParameter
	}

	provider, err := cfgnorm.SelectProvider(cfg.Provider, providers, "cache provider")
	if err != nil {
		return nil, err
	}

	// Everything below reads the defaulted copy. NewCache writing defaults into
	// the caller's config was a data race between two caches built
	// concurrently from one *Config.
	resolved := cfg.WithDefaults()

	// Resolved before the config's own rules, for the reason the provider is:
	// ozzo's validation.Errors is a map with no Unwrap, so a caller matching
	// memory.ErrUnknownEvictionPolicy would stop finding it the moment
	// validation reported the same typo first. Resolved only for a cache that
	// will be bounded, so an unbounded one is never failed by a policy it would
	// not have consulted.
	var policy memory.EvictionPolicy
	if provider == ProviderMemory && resolved.MaxEntries > 0 {
		if policy, err = memory.ParseEvictionPolicy(resolved.EvictionPolicy); err != nil {
			return nil, errors.Wrap(err, "resolving cache eviction policy")
		}
	}

	if err = resolved.validate(ctx); err != nil {
		return nil, errors.Wrap(err, "validating cache config")
	}

	switch provider {
	case ProviderMemory:
		// The janitor is detached from ctx's cancellation because ctx bounds
		// construction: a sweep tied to it would stop reclaiming entries the
		// moment a startup timeout ended. What ends the sweep is Close.
		memoryOpts := []memory.Option{
			memory.WithLogger(o.logger),
			memory.WithTracerProvider(o.tracerProvider),
			memory.WithMetricsProvider(o.metricsProvider),
			memory.WithJanitor(context.WithoutCancel(ctx), resolved.JanitorInterval.Duration()),
		}

		if resolved.MaxEntries > 0 {
			memoryOpts = append(memoryOpts, memory.WithMaxEntries(resolved.MaxEntries, policy))
		}

		c, cacheErr := memory.NewInMemoryCache[T](resolved.Expiry.Duration(), memoryOpts...)
		if cacheErr != nil {
			return nil, cacheErr
		}

		return c, nil
	case ProviderRedis:
		cb, breakerErr := circuitbreakingcfg.NewCircuitBreaker(ctx, &resolved.CircuitBreaker,
			circuitbreakingcfg.WithLogger(o.logger),
			circuitbreakingcfg.WithMetricsProvider(o.metricsProvider))
		if breakerErr != nil {
			return nil, errors.Wrap(breakerErr, "initializing cache circuit breaker")
		}
		c, cacheErr := redis.NewRedisCache[T](resolved.Redis, resolved.Expiry.Duration(), cb,
			redis.WithLogger(o.logger),
			redis.WithTracerProvider(o.tracerProvider),
			redis.WithMetricsProvider(o.metricsProvider))
		if cacheErr != nil {
			return nil, cacheErr
		}

		return c, nil
	default:
		return nil, errors.Wrapf(errors.ErrUnknownProvider, "cache provider %q", cfg.Provider)
	}
}
