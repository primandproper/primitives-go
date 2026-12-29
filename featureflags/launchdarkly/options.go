package launchdarkly

import (
	"github.com/primandproper/primitives-go/v3/observability/logging"
	"github.com/primandproper/primitives-go/v3/observability/metrics"
	"github.com/primandproper/primitives-go/v3/observability/tracing"

	"github.com/launchdarkly/go-server-sdk/v6/subsystems"
)

// Option configures the FeatureFlagManager this package constructs. The zero
// configuration works: an absent logger logs nowhere, an absent tracer
// provider traces nowhere, and an absent metrics provider records nothing.
type Option func(*options)

type options struct {
	logger          logging.Logger
	tracerProvider  tracing.Provider
	metricsProvider metrics.Provider
	// dataSource replaces LaunchDarkly's streaming connection. It is set only by
	// withDataSource, which exists for this package's tests.
	dataSource   subsystems.ComponentConfigurer[subsystems.DataSource]
	flagFiles    []string
	offline      bool
	useFlagFiles bool
}

func newOptions(opts []Option) *options {
	cfg := &options{}
	for _, opt := range opts {
		if opt != nil {
			opt(cfg)
		}
	}

	return cfg
}

// WithLogger attaches a logger.
func WithLogger(logger logging.Logger) Option {
	return func(o *options) { o.logger = logger }
}

// WithTracerProvider attaches a tracer provider, enabling spans on every
// evaluation.
func WithTracerProvider(tracerProvider tracing.Provider) Option {
	return func(o *options) { o.tracerProvider = tracerProvider }
}

// WithMetricsProvider attaches a metrics provider.
func WithMetricsProvider(metricsProvider metrics.Provider) Option {
	return func(o *options) { o.metricsProvider = metricsProvider }
}

// WithOffline builds a client that makes no network calls and answers every
// flag with its default.
//
// Offline means LaunchDarkly with no flags: nothing is fetched, no events are
// sent, and the *http.Client the constructor was given is never used.
// Construction returns at once rather than waiting out InitTimeout. Every
// evaluation answers as LaunchDarkly does for a flag nobody has created: the
// caller's default (false, for CanUseFeature) with featureflags.ErrFlagNotFound,
// and the circuit breaker hears a success, not a failure.
//
// Because that is indistinguishable from a deployment whose flags are all off,
// an offline manager says so: construction logs a Warn line through the
// manager's logger, and the logger and every evaluation's span and log
// context carry offline=true.
//
// It cannot be combined with WithFlagFiles; NewFeatureFlagManager reports
// ErrConflictingDataSources if both are given.
func WithOffline() Option {
	return func(o *options) { o.offline = true }
}

// WithFlagFiles reads flag data from local files instead of LaunchDarkly.
//
// The files are read once, when the client is built, in the SDK's file data
// source format: JSON or YAML with a "flagValues" object mapping flag keys to
// values, a "flags" object holding full flag definitions as LaunchDarkly serves
// them, or both. A missing or malformed file, or a flag key defined twice, is a
// construction error. Analytics events are not sent while flags come from
// files.
//
// A later WithFlagFiles replaces the paths an earlier one gave. Calling it with
// no paths is ErrNoFlagFiles at construction, and combining it with WithOffline
// is ErrConflictingDataSources.
func WithFlagFiles(paths ...string) Option {
	return func(o *options) {
		o.useFlagFiles = true
		o.flagFiles = append([]string(nil), paths...)
	}
}

// withDataSource replaces the LaunchDarkly data source with one built in a
// test, which is how this package's tests supply flag data without the
// network. Analytics events are disabled with it, as with WithFlagFiles.
func withDataSource(dataSource subsystems.ComponentConfigurer[subsystems.DataSource]) Option {
	return func(o *options) { o.dataSource = dataSource }
}
