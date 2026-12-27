package posthog

import (
	"context"
	"errors"
	"fmt"

	"github.com/primandproper/primitives-go/v3/circuitbreaking"
	circuitbreakingcfg "github.com/primandproper/primitives-go/v3/circuitbreaking/config"
	platformerrors "github.com/primandproper/primitives-go/v3/errors"
	"github.com/primandproper/primitives-go/v3/featureflags"
	"github.com/primandproper/primitives-go/v3/featureflags/internal/openfeatureflags"
	"github.com/primandproper/primitives-go/v3/identifiers"
	"github.com/primandproper/primitives-go/v3/internal/teardown"
	"github.com/primandproper/primitives-go/v3/observability"
	"github.com/primandproper/primitives-go/v3/observability/metrics"

	openfeatureposthog "github.com/dhaus67/openfeature-posthog-go"
	"github.com/open-feature/go-sdk/openfeature"
	"github.com/posthog/posthog-go"
)

const (
	serviceName  = "posthog_feature_flag_manager"
	clientDomain = "posthog_feature_flags"
)

var (
	ErrNilConfig          = platformerrors.New("missing posthog config")
	ErrMissingCredentials = platformerrors.New("missing PostHog credentials")
	// ErrInvalidPollInterval is returned for a WithPollInterval that is zero or
	// negative.
	ErrInvalidPollInterval = platformerrors.New("PostHog poll interval must be positive")
)

var _ featureflags.FeatureFlagManager = (*FeatureFlagManager)(nil)

type (
	// FeatureFlagManager is the PostHog featureflags.FeatureFlagManager
	// implementation, by way of OpenFeature. It is exported, and returned by
	// NewFeatureFlagManager, so a caller who has chosen PostHog can depend on that
	// choice rather than on the interface every flag backend shares.
	FeatureFlagManager struct {
		posthogClient posthog.Client
		// Evaluator is the flag evaluation every OpenFeature-backed provider
		// here does; see featureflags/internal/openfeatureflags. Embedded, so
		// this type still presents the whole featureflags.FeatureFlagManager
		// surface.
		openfeatureflags.Evaluator
		closing teardown.Once
	}
)

// NewFeatureFlagManager constructs a PostHog FeatureFlagManager backed by
// OpenFeature.
func NewFeatureFlagManager(cfg *Config, circuitBreaker circuitbreaking.CircuitBreaker, opts ...Option) (*FeatureFlagManager, error) {
	if cfg == nil {
		return nil, ErrNilConfig
	}

	if cfg.ProjectAPIKey == "" {
		return nil, platformerrors.Wrap(ErrMissingCredentials, "missing credential 'ProjectAPIKey'")
	}

	if cfg.PersonalAPIKey == "" {
		return nil, platformerrors.Wrap(ErrMissingCredentials, "missing credential 'PersonalAPIKey'")
	}

	o := newOptions(opts)
	if o.pollInterval != nil && *o.pollInterval <= 0 {
		return nil, platformerrors.Wrapf(ErrInvalidPollInterval, "got %s", *o.pollInterval)
	}

	// Built before anything that can fail: the teardown paths below log, and an
	// absent logger must log nowhere rather than panic on the one path that
	// exists to clean up after another failure.
	o11y := observability.NewObserver(serviceName, o.logger, o.tracerProvider)

	// Create the metric instruments before the client/provider so a counter failure
	// returns without having registered a global provider or opened a client to leak.
	mp := metrics.EnsureMetricsProvider(o.metricsProvider)

	evalCounter, err := mp.NewInt64Counter(fmt.Sprintf("%s_evaluations", serviceName))
	if err != nil {
		return nil, platformerrors.Wrap(err, "creating eval counter")
	}

	errorCounter, err := mp.NewInt64Counter(fmt.Sprintf("%s_errors", serviceName))
	if err != nil {
		return nil, platformerrors.Wrap(err, "creating error counter")
	}

	// Counted apart from errors because the remedies differ: a missing flag is
	// answered by creating the flag, an error by fixing the provider. A sustained
	// rise here usually means a flag name shipped in code that nobody has created.
	notFoundCounter, err := mp.NewInt64Counter(fmt.Sprintf("%s_flags_not_found", serviceName))
	if err != nil {
		return nil, platformerrors.Wrap(err, "creating flag-not-found counter")
	}

	latencyHist, err := mp.NewFloat64Histogram(fmt.Sprintf("%s_latency_ms", serviceName))
	if err != nil {
		return nil, platformerrors.Wrap(err, "creating latency histogram")
	}

	// Each manager binds its own OpenFeature domain so a second manager can't rebind
	// the domain (and thus the provider/client) out from under an existing one.
	domain := fmt.Sprintf("%s_%s", clientDomain, identifiers.New())

	// A setting left unset stays at its zero value, which the SDK replaces with
	// its own default.
	phc := posthog.Config{
		PersonalApiKey: cfg.PersonalAPIKey.Reveal(),
		Endpoint:       cfg.Endpoint,
	}

	if o.pollInterval != nil {
		phc.DefaultFeatureFlagsPollingInterval = *o.pollInterval
	}

	if o.sdkConfigObserver != nil {
		o.sdkConfigObserver(phc)
	}

	client, err := posthog.NewWithConfig(
		cfg.ProjectAPIKey.Reveal(),
		phc,
	)
	if err != nil {
		return nil, platformerrors.Wrap(err, "failed to create posthog client")
	}

	provider := openfeatureposthog.NewProvider(client)
	if err = openfeature.SetNamedProviderAndWait(domain, provider); err != nil {
		if closeErr := client.Close(); closeErr != nil {
			o11y.Logger().Error("error closing OpenFeatureFlag client", closeErr)
		}
		return nil, platformerrors.Wrap(err, "failed to set OpenFeature provider")
	}

	ofClient := openfeature.NewClient(domain)

	ffm := &FeatureFlagManager{
		posthogClient:   client,
		O11y:            o11y,
		Client:          ofClient,
		CircuitBreaker:  circuitbreakingcfg.EnsureCircuitBreaker(circuitBreaker, circuitbreakingcfg.WithLogger(o.logger)),
		Domain:          domain,
		EvalCounter:     evalCounter,
		ErrorCounter:    errorCounter,
		NotFoundCounter: notFoundCounter,
		LatencyHist:     latencyHist,
	}

	return ffm, nil
}

// Close closes the PostHog client and detaches it from OpenFeature's
// process-global provider registry.
//
// Each construction registers a uniquely-named provider in that registry, which
// has no removal API — so without the swap below, every reload cycle left
// another registration holding a reference to a client that had just been
// closed, and the process accumulated them until it exited. Replacing the
// registration with the no-op provider releases the client; the (small,
// clientless) map entry itself is not removable and is left behind.
func (f *FeatureFlagManager) Close() error {
	return f.Shutdown(context.Background())
}

// Shutdown does what Close does, and returns when that finishes or when ctx is
// done, whichever is first. An error matching ctx's means the client was still
// flushing.
//
// Close and Shutdown share one release: whichever is called first performs it,
// and both report how it went.
func (f *FeatureFlagManager) Shutdown(ctx context.Context) error {
	return f.closing.Do(ctx, f.release)
}

func (f *FeatureFlagManager) release() error {
	var errs []error

	if err := f.Detach(); err != nil {
		errs = append(errs, err)
	}

	if err := f.posthogClient.Close(); err != nil {
		errs = append(errs, err)
	}

	return errors.Join(errs...)
}
