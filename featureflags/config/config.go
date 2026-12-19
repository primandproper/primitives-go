// Package featureflagscfg selects and builds a featureflags.FeatureFlagManager
// from configuration: LaunchDarkly, PostHog, or the noop manager.
//
// The two vendor providers differ only in construction and shutdown — both
// evaluate through the same OpenFeature client underneath — so the choice here
// is about which service holds the flags rather than about how they are read.
// The noop manager answers every flag with the default the caller passed, which
// is why it has to be named: it is indistinguishable from a rollout that has not
// started.
//
// The *http.Client is a dependency rather than an option, so the transport the
// vendor SDK uses stays the deployment's to configure.
package featureflagscfg

import (
	"context"
	"net/http"
	"strings"

	"github.com/primandproper/primitives-go/v3/circuitbreaking"
	circuitbreakingcfg "github.com/primandproper/primitives-go/v3/circuitbreaking/config"
	"github.com/primandproper/primitives-go/v3/config/cfgnorm"
	"github.com/primandproper/primitives-go/v3/errors"
	"github.com/primandproper/primitives-go/v3/featureflags"
	"github.com/primandproper/primitives-go/v3/featureflags/launchdarkly"
	"github.com/primandproper/primitives-go/v3/featureflags/noop"
	"github.com/primandproper/primitives-go/v3/featureflags/posthog"

	validation "github.com/go-ozzo/ozzo-validation/v4"
)

const (
	// ProviderLaunchDarkly is used to indicate the LaunchDarkly provider.
	ProviderLaunchDarkly = "launchdarkly"
	// ProviderPostHog is used to indicate the PostHog provider.
	ProviderPostHog = "posthog"
	// ProviderNoop reports every flag as its default. It must be selected
	// deliberately — an unset or typo'd provider is an error, because a manager
	// that silently answers "off" for everything looks like a quiet rollout.
	ProviderNoop = "noop"
)

type (
	// Config configures our feature flag manager.
	Config struct {
		LaunchDarkly   *launchdarkly.Config      `env:",init"    envPrefix:"LAUNCH_DARKLY_"    json:"launchDarkly,omitempty"        yaml:"launchDarkly,omitempty"`
		PostHog        *posthog.Config           `env:",init"    envPrefix:"POSTHOG_"          json:"posthog,omitempty"             yaml:"posthog,omitempty"`
		Provider       string                    `env:"PROVIDER" json:"provider,omitempty"     yaml:"provider,omitempty"`
		CircuitBreaker circuitbreakingcfg.Config `env:",init"    envPrefix:"CIRCUIT_BREAKING_" json:"circuitBreakerConfig,omitzero" yaml:"circuitBreakerConfig,omitempty"`
	}
)

var _ validation.ValidatableWithContext = (*Config)(nil)

// WithDefaults returns a copy of cfg with its circuit breaker's defaults
// applied. It never modifies cfg.
func (cfg Config) WithDefaults() Config {
	cfg.CircuitBreaker = cfg.CircuitBreaker.WithDefaults()

	return cfg
}

// ValidateWithContext validates cfg with its defaults applied. It never
// modifies cfg.
func (cfg *Config) ValidateWithContext(ctx context.Context) error {
	resolved := cfg.WithDefaults()

	// Release the sub-configs env parsing's ",init" allocated and nothing filled in.
	// Without this they reach their own validation, which requires the credentials
	// they would need if they were the selected provider — and rejects every config
	// that named a different one. It releases them from the copy, not from cfg.
	cfgnorm.ZeroToNil(&resolved.LaunchDarkly)
	cfgnorm.ZeroToNil(&resolved.PostHog)

	return validation.ValidateStructWithContext(ctx, &resolved,
		validation.Field(&resolved.Provider, validation.Required, validation.In(ProviderLaunchDarkly, ProviderPostHog, ProviderNoop)),
		validation.Field(&resolved.LaunchDarkly, validation.When(resolved.Provider == ProviderLaunchDarkly, validation.Required)),
		validation.Field(&resolved.PostHog, validation.When(resolved.Provider == ProviderPostHog, validation.Required)),
	)
}

// NewFeatureFlagManager builds the configured feature flag manager.
//
// Each provider is built into a variable and returned only once its error is
// known to be nil. The provider constructors return their own concrete types,
// so returning one straight through would convert a nil *launchdarkly.FeatureFlagManager into a
// non-nil featureflags.FeatureFlagManager on the error path, and a caller testing the result against
// nil would find a manager that panics on first use.
func (cfg *Config) NewFeatureFlagManager(ctx context.Context, httpClient *http.Client, circuitBreaker circuitbreaking.CircuitBreaker, opts ...Option) (featureflags.FeatureFlagManager, error) {
	o := newOptions(opts)
	logger, tracerProvider, metricsProvider := o.logger, o.tracerProvider, o.metricsProvider

	// Everything below reads the defaulted copy; the receiver is the caller's.
	c := cfg.WithDefaults()

	if err := c.ValidateWithContext(ctx); err != nil {
		return nil, errors.Wrap(err, "validating feature flag config")
	}

	switch strings.TrimSpace(strings.ToLower(c.Provider)) {
	case ProviderLaunchDarkly:
		m, managerErr := launchdarkly.NewFeatureFlagManager(c.LaunchDarkly, httpClient, circuitBreaker, launchdarkly.WithLogger(logger), launchdarkly.WithTracerProvider(tracerProvider), launchdarkly.WithMetricsProvider(metricsProvider))
		if managerErr != nil {
			return nil, managerErr
		}

		return m, nil
	case ProviderPostHog:
		m, managerErr := posthog.NewFeatureFlagManager(c.PostHog, circuitBreaker, posthog.WithLogger(logger), posthog.WithTracerProvider(tracerProvider), posthog.WithMetricsProvider(metricsProvider))
		if managerErr != nil {
			return nil, managerErr
		}

		return m, nil
	case ProviderNoop:
		return noop.NewFeatureFlagManager(), nil
	default:
		return nil, errors.Wrapf(errors.ErrUnknownProvider, "feature flag provider %q", c.Provider)
	}
}
