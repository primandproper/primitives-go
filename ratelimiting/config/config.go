// Package ratelimitingcfg selects and builds a rate limiter from configuration:
// the in-process memory limiter, the Redis-backed one, or noop.
//
// The rate and burst are shared across providers, but they mean different
// things: the memory limiter enforces them per replica, so a fleet of N allows
// N times what the config says, while the Redis limiter enforces them once for
// the fleet. MaxLimiters bounds how many per-key limiters the memory provider
// retains and is ignored by the others, which keep no per-key state here.
//
// Every limiter needs a Name, whichever provider it uses. Only the Redis limiter
// reads it, to keep its counts apart from those of other limiters on the same
// Redis.
package ratelimitingcfg

import (
	"context"
	"slices"

	"github.com/primandproper/primitives-go/v3/config/cfgnorm"
	"github.com/primandproper/primitives-go/v3/errors"
	"github.com/primandproper/primitives-go/v3/ratelimiting"
	"github.com/primandproper/primitives-go/v3/ratelimiting/internal/limitername"
	"github.com/primandproper/primitives-go/v3/ratelimiting/noop"
	redisrl "github.com/primandproper/primitives-go/v3/ratelimiting/redis"

	validation "github.com/go-ozzo/ozzo-validation/v4"
)

const (
	// ProviderMemory selects the in-process limiter.
	ProviderMemory = "memory"
	// ProviderNoop selects a limiter that allows everything. It must be chosen
	// deliberately — an unset or unrecognized provider is an error, because a
	// limiter that silently stops limiting is indistinguishable from one that is
	// simply never hit.
	ProviderNoop = "noop"
	// ProviderRedis selects the redis-backed limiter.
	ProviderRedis = "redis"

	defaultRequestsPerSec = 10.0
	defaultBurstSize      = 20
)

// providers are every provider this package implements. The dispatch switch and
// ValidateWithContext both read it, so they cannot drift apart.
var providers = []string{ProviderMemory, ProviderNoop, ProviderRedis}

// Config configures rate limiting.
type Config struct {
	// Name identifies this limiter, and is required for every provider. It may
	// hold no colon or whitespace. The Redis limiter writes it into its keys, so
	// limiters sharing a Redis need different names; the others do not use it.
	//
	// Redis.Name takes this value when it is unset. Setting it to anything else
	// is a validation error.
	Name           string         `env:"NAME"             json:"name,omitempty"              yaml:"name,omitempty"`
	Provider       string         `env:"PROVIDER"         json:"provider,omitempty"          yaml:"provider,omitempty"`
	Redis          redisrl.Config `env:",init"            envPrefix:"REDIS_"                 json:"redis,omitzero"              yaml:"redis,omitempty"`
	RequestsPerSec float64        `env:"REQUESTS_PER_SEC" json:"requestsPerSecond,omitempty" yaml:"requestsPerSecond,omitempty"`
	BurstSize      int            `env:"BURST_SIZE"       json:"burstSize,omitempty"         yaml:"burstSize,omitempty"`
	// MaxLimiters caps how many per-key limiters the memory provider holds at
	// once. Unset, it takes ratelimiting.DefaultMaxLimiters; negative removes the
	// bound, which is only safe where the key space is known to be small. It is
	// ignored by the other providers, which keep no per-key state in this
	// process.
	MaxLimiters int `env:"MAX_LIMITERS" json:"maxLimiters,omitempty" yaml:"maxLimiters,omitempty"`
}

var _ validation.ValidatableWithContext = (*Config)(nil)

// WithDefaults returns a copy of cfg with every unset field given its default.
// It never modifies cfg.
//
// MaxLimiters is defaulted to ratelimiting.DefaultMaxLimiters, the package
// that honors it, rather than to a copy of its value here. A negative
// MaxLimiters is a setting — no bound — and is kept.
//
// An unset Redis.Name takes Name, so a limiter is named once.
func (cfg Config) WithDefaults() Config {
	if cfg.RequestsPerSec == 0 {
		cfg.RequestsPerSec = defaultRequestsPerSec
	}

	if cfg.BurstSize == 0 {
		cfg.BurstSize = defaultBurstSize
	}

	if cfg.MaxLimiters == 0 {
		cfg.MaxLimiters = ratelimiting.DefaultMaxLimiters
	}

	if cfg.Redis.Name == "" {
		cfg.Redis.Name = cfg.Name
	}

	return cfg
}

// ValidateWithContext validates cfg with its defaults applied, so an unset
// RequestsPerSec is the documented default rather than a validation failure; a
// negative one is still rejected, because a negative rate rejects every
// request.
func (cfg *Config) ValidateWithContext(ctx context.Context) error {
	resolved := cfg.WithDefaults()

	return validation.ValidateStructWithContext(ctx, &resolved,
		validation.Field(&resolved.Name, validation.By(limitername.Validate)),
		validation.Field(&resolved.Provider, validation.Required, validation.By(func(any) error {
			if !slices.Contains(providers, cfgnorm.Provider(resolved.Provider)) {
				return errors.Wrapf(errors.ErrUnknownProvider, "rate limiter provider %q", resolved.Provider)
			}

			return nil
		})),
		// A Redis block copied between limiters with its name still in it would
		// put both on the same keys, so a second name is refused, not preferred.
		validation.Field(&resolved.Redis, validation.By(func(any) error {
			if resolved.Redis.Name != resolved.Name {
				return errors.Newf("redis limiter name %q differs from the limiter name %q", resolved.Redis.Name, resolved.Name)
			}

			return nil
		})),
		validation.Field(&resolved.RequestsPerSec, validation.Min(0.0)),
		validation.Field(&resolved.BurstSize, validation.Min(0)),
	)
}

// NewRateLimiter returns a RateLimiter from config.
//
// It builds from cfg's defaulted copy (see WithDefaults) and never writes to
// cfg.
//
// Each provider is built into a variable and returned only once its error is
// known to be nil. The provider constructors return their own concrete types,
// so returning one straight through would convert a nil *redis.RateLimiter into a
// non-nil ratelimiting.RateLimiter on the error path, and a caller testing the result against
// nil would find a limiter that panics on first use.
func NewRateLimiter(
	ctx context.Context,
	cfg *Config,
	opts ...Option,
) (ratelimiting.RateLimiter, error) {
	o := newOptions(opts)
	logger, tracerProvider, metricsProvider := o.logger, o.tracerProvider, o.metricsProvider

	if cfg == nil {
		return nil, errors.ErrNilInputParameter
	}

	resolved := cfg.WithDefaults()

	// Checked before the rest of the config so an unrecognized provider reports
	// ErrUnknownProvider rather than a downstream consequence of it.
	provider, err := cfgnorm.SelectProvider(resolved.Provider, providers, "rate limiter provider")
	if err != nil {
		return nil, err
	}

	if err = resolved.ValidateWithContext(ctx); err != nil {
		return nil, errors.Wrap(err, "validating rate limiter config")
	}

	switch provider {
	case ProviderNoop:
		return noop.NewRateLimiter(), nil
	case ProviderMemory:
		memoryOpts := []ratelimiting.Option{
			ratelimiting.WithLogger(logger),
			ratelimiting.WithTracerProvider(tracerProvider),
			ratelimiting.WithMetricsProvider(metricsProvider),
		}

		// Always set: WithDefaults has already resolved an unset bound to
		// ratelimiting.DefaultMaxLimiters, the package that honors it.
		memoryOpts = append(memoryOpts, ratelimiting.WithMaxLimiters(resolved.MaxLimiters))

		// The in-memory limiter's eviction sweep runs on a context of its own,
		// deliberately: this one bounds construction, and a sweep tied to it
		// would stop reclaiming keys the moment startup finished. What ends the
		// sweep is Close.
		//
		//nolint:contextcheck // the sweep outlives this ctx by design; see above.
		l, limiterErr := ratelimiting.NewInMemoryRateLimiter(resolved.RequestsPerSec, resolved.BurstSize, memoryOpts...)
		if limiterErr != nil {
			return nil, limiterErr
		}

		return l, nil
	case ProviderRedis:
		l, limiterErr := redisrl.NewRedisRateLimiter(ctx, resolved.Redis, resolved.RequestsPerSec, resolved.BurstSize,
			redisrl.WithLogger(logger),
			redisrl.WithTracerProvider(tracerProvider),
			redisrl.WithMetricsProvider(metricsProvider))
		if limiterErr != nil {
			return nil, limiterErr
		}

		return l, nil
	default:
		return nil, errors.Wrapf(errors.ErrUnknownProvider, "rate limiter provider %q", cfg.Provider)
	}
}
