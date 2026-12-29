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

// WithDefaults returns a copy of cfg with every unset field given its default,
// in its circuit breaker and in the LaunchDarkly sub-config when it is present.
// It never modifies cfg: a present sub-config is copied before it is defaulted,
// so the copy shares no pointer with cfg that it has written through. An absent
// sub-config stays absent.
func (cfg Config) WithDefaults() Config {
	if cfg.LaunchDarkly != nil {
		launchDarklyCfg := cfg.LaunchDarkly.WithDefaults()
		cfg.LaunchDarkly = &launchDarklyCfg
	}

	cfg.CircuitBreaker = cfg.CircuitBreaker.WithDefaults()

	return cfg
}

// ValidateWithContext validates cfg with its defaults applied. It never
// modifies cfg.
//
// The sub-config for a provider that was not selected is skipped rather than
// merely unguarded: ozzo validates any non-nil pointer to a Validatable once a
// field's rules have run, and env:",init" leaves every sub-config non-nil, so
// an unselected one would be held to the credentials it would need if it were
// selected. Releasing the empty ones is not enough, because WithDefaults has
// already given an empty LaunchDarkly sub-config its timeout by then.
func (cfg *Config) ValidateWithContext(ctx context.Context) error {
	resolved := cfg.WithDefaults()

	return validation.ValidateStructWithContext(ctx, &resolved,
		validation.Field(&resolved.Provider, validation.Required, validation.In(ProviderLaunchDarkly, ProviderPostHog, ProviderNoop)),
		validation.Field(&resolved.LaunchDarkly, validation.Skip.When(resolved.Provider != ProviderLaunchDarkly), validation.Required),
		validation.Field(&resolved.PostHog, validation.Skip.When(resolved.Provider != ProviderPostHog), validation.Required),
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
