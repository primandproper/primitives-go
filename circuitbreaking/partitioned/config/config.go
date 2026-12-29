// Package partitionedcfg builds a partitioned.KeyedCircuitBreaker from one base
// circuitbreakingcfg.Config: a breaker per declared key, plus a global one that
// every undeclared key shares.
//
// Keys are declared rather than discovered, which is what keeps an unbounded key
// space from becoming an unbounded number of breakers. Every breaker it builds
// records into the base package's instruments, distinguished by a "partition"
// attribute carrying the key — "global" for the fallback — so one partition
// tripping is legible without one instrument per partition.
package partitionedcfg

import (
	"context"

	"github.com/primandproper/primitives-go/v3/circuitbreaking"
	circuitbreakingcfg "github.com/primandproper/primitives-go/v3/circuitbreaking/config"
	"github.com/primandproper/primitives-go/v3/circuitbreaking/partitioned"
	"github.com/primandproper/primitives-go/v3/errors"
	"github.com/primandproper/primitives-go/v3/observability/logging"

	validation "github.com/go-ozzo/ozzo-validation/v4"
	"go.opentelemetry.io/otel/attribute"
)

const (
	// partitionAttributeKey is the metric attribute used to distinguish breakers that share counter names.
	partitionAttributeKey = "partition"

	// globalPartition is the partition attribute value used for the shared fallback breaker.
	globalPartition = "global"
)

// Config configures a partitioned (keyed) circuit breaker.
type Config struct {
	Keys []string                  `env:"KEYS"  json:"circuitBreakerKeys,omitempty" yaml:"circuitBreakerKeys,omitempty"`
	Base circuitbreakingcfg.Config `env:",init" envPrefix:"BASE_"                   json:"base,omitzero"                yaml:"base,omitempty"`
}

var _ validation.ValidatableWithContext = (*Config)(nil)

// WithDefaults returns a copy of cfg with its base breaker's defaults applied.
// It never modifies cfg.
func (cfg Config) WithDefaults() Config {
	cfg.Base = cfg.Base.WithDefaults()

	return cfg
}

// ValidateWithContext validates cfg with its defaults applied.
func (cfg *Config) ValidateWithContext(ctx context.Context) error {
	resolved := cfg.WithDefaults()

	if err := resolved.Base.ValidateWithContext(ctx); err != nil {
		return err
	}

	return validation.ValidateStructWithContext(ctx, &resolved,
		validation.Field(&resolved.Keys, validation.Each(validation.Required)),
	)
}

// NewKeyedCircuitBreaker provides a KeyedCircuitBreaker.
//
// It is a free function and not also a method on Config. Two exported names
// for one behavior is two places for a caller to read a different contract,
// and this is the spelling every sibling seam's constructor uses.
func NewKeyedCircuitBreaker(ctx context.Context, cfg *Config, opts ...Option) (partitioned.KeyedCircuitBreaker, error) {
	o := newOptions(opts)
	logger, metricsProvider := o.logger, o.metricsProvider

	if cfg == nil {
		return nil, errors.ErrNilInputParameter
	}

	logger = logging.EnsureLogger(logger)

	resolved := cfg.WithDefaults()

	if err := resolved.ValidateWithContext(ctx); err != nil {
		return nil, errors.Wrap(err, "validating keyed circuit breaker config")
	}

	global, err := circuitbreakingcfg.NewCircuitBreaker(ctx, &resolved.Base, circuitbreakingcfg.WithLogger(logger), circuitbreakingcfg.WithMetricsProvider(metricsProvider), circuitbreakingcfg.WithMetricAttributes(attribute.String(partitionAttributeKey, globalPartition)))
	if err != nil {
		return nil, errors.Wrap(err, "providing global circuit breaker")
	}

	breakers := make(map[string]circuitbreaking.CircuitBreaker, len(resolved.Keys))
	for _, key := range resolved.Keys {
		cb, cbErr := circuitbreakingcfg.NewCircuitBreaker(ctx, &resolved.Base, circuitbreakingcfg.WithLogger(logger), circuitbreakingcfg.WithMetricsProvider(metricsProvider), circuitbreakingcfg.WithMetricAttributes(attribute.String(partitionAttributeKey, key)))
		if cbErr != nil {
			return nil, errors.Wrapf(cbErr, "providing circuit breaker for key %q", key)
		}

		breakers[key] = cb
	}

	return partitioned.NewKeyedCircuitBreaker(global, breakers), nil
}
