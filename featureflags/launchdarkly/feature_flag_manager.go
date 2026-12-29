package launchdarkly

import (
	"context"
	"errors"
	"fmt"
	"io"
	"net/http"
	"sync/atomic"

	"github.com/primandproper/primitives-go/v3/circuitbreaking"
	circuitbreakingcfg "github.com/primandproper/primitives-go/v3/circuitbreaking/config"
	platformerrors "github.com/primandproper/primitives-go/v3/errors"
	"github.com/primandproper/primitives-go/v3/featureflags"
	"github.com/primandproper/primitives-go/v3/featureflags/internal/openfeatureflags"
	"github.com/primandproper/primitives-go/v3/identifiers"
	"github.com/primandproper/primitives-go/v3/internal/teardown"
	"github.com/primandproper/primitives-go/v3/observability"
	"github.com/primandproper/primitives-go/v3/observability/metrics"

	ld "github.com/launchdarkly/go-server-sdk/v6"
	"github.com/launchdarkly/go-server-sdk/v6/ldcomponents"
	"github.com/launchdarkly/go-server-sdk/v6/ldfiledata"
	"github.com/launchdarkly/go-server-sdk/v6/subsystems"
	"github.com/launchdarkly/go-server-sdk/v6/subsystems/ldstoreimpl"
	"github.com/launchdarkly/go-server-sdk/v6/subsystems/ldstoretypes"
	ofld "github.com/open-feature/go-sdk-contrib/providers/launchdarkly/pkg"
	"github.com/open-feature/go-sdk/openfeature"
)

const (
	serviceName  = "launchdarkly_feature_flag_manager"
	clientDomain = "launchdarkly_feature_flags"

	// offlineKey is the attribute an offline manager carries on its logger and
	// on every evaluation.
	offlineKey = "offline"
	// offlineWarning is logged once, at Warn, when an offline manager is built.
	offlineWarning = "LaunchDarkly feature flags are OFFLINE: no network calls will be made, no flags exist, and every flag evaluates to the caller's default"
)

var (
	ErrMissingHTTPClient = platformerrors.New("missing HTTP client")
	ErrNilConfig         = platformerrors.New("missing launchdarkly config")
	ErrMissingSDKKey     = platformerrors.New("missing SDK key")
	// ErrNegativeInitTimeout is returned for a Config whose InitTimeout is
	// negative. Zero is unset, and takes DefaultInitTimeout.
	ErrNegativeInitTimeout = platformerrors.New("negative LaunchDarkly init timeout")
	// ErrConflictingDataSources is returned when WithOffline and WithFlagFiles
	// are both given: an offline client reads no flag data, files included.
	ErrConflictingDataSources = platformerrors.New("offline mode and flag files are mutually exclusive")
	// ErrNoFlagFiles is returned when WithFlagFiles is given no paths.
	ErrNoFlagFiles = platformerrors.New("no flag files given")
)

var _ featureflags.FeatureFlagManager = (*FeatureFlagManager)(nil)

type (
	// FeatureFlagManager is the LaunchDarkly featureflags.FeatureFlagManager
	// implementation, by way of OpenFeature. It is exported, and returned by
	// NewFeatureFlagManager, so a caller who has chosen LaunchDarkly can depend on
	// that choice rather than on the interface every flag backend shares.
	FeatureFlagManager struct {
		// ldClient is only ever closed here; evaluation goes through the
		// Evaluator. It is an io.Closer so a test can stand in for the SDK.
		ldClient io.Closer
		// Evaluator is the flag evaluation every OpenFeature-backed provider
		// here does; see featureflags/internal/openfeatureflags. Embedded, so
		// this type still presents the whole featureflags.FeatureFlagManager
		// surface.
		openfeatureflags.Evaluator
		closing teardown.Once
	}
)

// NewFeatureFlagManager constructs a LaunchDarkly FeatureFlagManager backed by
// OpenFeature.
func NewFeatureFlagManager(cfg *Config, httpClient *http.Client, circuitBreaker circuitbreaking.CircuitBreaker, opts ...Option) (*FeatureFlagManager, error) {
	if httpClient == nil {
		return nil, ErrMissingHTTPClient
	}

	if cfg == nil {
		return nil, ErrNilConfig
	}

	// Everything below reads the defaulted copy; cfg is the caller's.
	resolved := cfg.WithDefaults()

	if resolved.SDKKey == "" {
		return nil, ErrMissingSDKKey
	}

	if resolved.InitTimeout < 0 {
		return nil, ErrNegativeInitTimeout
	}

	o := newOptions(opts)

	// Built before anything that can fail: the teardown paths below log, and an
	// absent logger must log nowhere rather than panic on the one path that
	// exists to clean up after another failure.
	//
	// An offline manager carries offline=true on its logger and on every
	// evaluation's span and log context, so a manager that was switched offline
	// by accident is visible wherever its evaluations are, not only at startup.
	var o11yValues map[string]any
	if o.offline {
		o11yValues = map[string]any{offlineKey: true}
	}
	o11y := observability.NewObserverWithValues(serviceName, o.logger, o.tracerProvider, o11yValues)

	ldConfig, err := o.ldConfig(httpClient)
	if err != nil {
		return nil, err
	}

	if o.offline {
		o11y.Logger().Warn(offlineWarning)
	}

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

	client, err := ld.MakeCustomClient(
		resolved.SDKKey.Reveal(),
		ldConfig,
		resolved.InitTimeout.Duration(),
	)
	if err != nil {
		// The SDK hands back a live client alongside a failed or timed-out
		// initialization, still retrying in the background; it is closed here
		// because nothing else holds it.
		if client != nil {
			if closeErr := client.Close(); closeErr != nil {
				o11y.Logger().Error("error closing LaunchDarkly client", closeErr)
			}
		}
		return nil, platformerrors.Wrap(err, "error initializing LaunchDarkly client")
	}

	provider := ofld.NewProvider(client)
	if err = openfeature.SetNamedProviderAndWait(domain, provider); err != nil {
		if closeErr := client.Close(); closeErr != nil {
			o11y.Logger().Error("error closing OpenFeatureFlag client", closeErr)
		}
		return nil, platformerrors.Wrap(err, "failed to set OpenFeature provider")
	}

	ofClient := openfeature.NewClient(domain)

	ffm := &FeatureFlagManager{
		ldClient:        client,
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

// ldConfig builds the SDK configuration the options describe. The SDK's types
// stay in here: a caller reaches the data source through WithOffline and
// WithFlagFiles, never through ld.Config.
func (o *options) ldConfig(httpClient *http.Client) (ld.Config, error) {
	ldConfig := ld.Config{
		HTTP: ldcomponents.HTTPConfiguration().HTTPClientFactory(func() *http.Client { return httpClient }),
	}

	if o.useFlagFiles && len(o.flagFiles) == 0 {
		return ld.Config{}, ErrNoFlagFiles
	}

	sources := 0
	for _, chosen := range []bool{o.offline, o.useFlagFiles, o.dataSource != nil} {
		if chosen {
			sources++
		}
	}

	if sources > 1 {
		return ld.Config{}, ErrConflictingDataSources
	}

	switch {
	case o.offline:
		// Not the SDK's own Config.Offline: that answers every evaluation as
		// "client not ready", an error the circuit breaker scores as a failure.
		// An empty data source is a LaunchDarkly with no flags, which answers
		// the same defaults as a correct negative.
		ldConfig.DataSource = emptyDataSource{}
		ldConfig.Events = ldcomponents.NoEvents()
	case o.useFlagFiles:
		ldConfig.DataSource = ldfiledata.DataSource().FilePaths(o.flagFiles...)
		ldConfig.Events = ldcomponents.NoEvents()
	case o.dataSource != nil:
		ldConfig.DataSource = o.dataSource
		ldConfig.Events = ldcomponents.NoEvents()
	}

	return ldConfig, nil
}

// emptyDataSource is the data source WithOffline installs: it starts at once,
// holding no flags and no segments, and never touches the network.
type emptyDataSource struct{}

func (emptyDataSource) Build(clientContext subsystems.ClientContext) (subsystems.DataSource, error) {
	return &emptyDataSourceInstance{sink: clientContext.GetDataSourceUpdateSink()}, nil
}

type emptyDataSourceInstance struct {
	sink        subsystems.DataSourceUpdateSink
	initialized atomic.Bool
}

func (d *emptyDataSourceInstance) Start(closeWhenReady chan<- struct{}) {
	d.initialized.Store(d.sink.Init([]ldstoretypes.Collection{
		{Kind: ldstoreimpl.Features()},
		{Kind: ldstoreimpl.Segments()},
	}))
	close(closeWhenReady)
}

func (d *emptyDataSourceInstance) IsInitialized() bool { return d.initialized.Load() }

func (d *emptyDataSourceInstance) Close() error { return nil }

// Close closes the LaunchDarkly client and detaches it from OpenFeature's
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

	if err := f.ldClient.Close(); err != nil {
		errs = append(errs, err)
	}

	return errors.Join(errs...)
}
