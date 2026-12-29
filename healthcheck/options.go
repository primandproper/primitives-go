package healthcheck

import (
	"time"

	"github.com/primandproper/primitives-go/v3/observability"
	"github.com/primandproper/primitives-go/v3/observability/logging"
	"github.com/primandproper/primitives-go/v3/observability/metrics"
	"github.com/primandproper/primitives-go/v3/observability/tracing"
)

// Option configures a CheckerRegistry. The zero configuration works: an absent
// logger logs nowhere, an absent tracer provider traces nowhere, and an absent
// metrics provider records nothing.
//
// Worth setting, though — all three of them. This package's entire job is
// noticing that something is wrong, and a registry with no observability
// notices it into a JSON body that only whatever polled the probe ever reads.
type Option func(*options)

const (
	// DefaultMinInterval is how long a run's results are served before the
	// checkers run again, when WithMinInterval does not say otherwise.
	DefaultMinInterval = time.Second

	// DefaultCheckTimeout bounds each individual check when WithCheckTimeout does
	// not say otherwise.
	DefaultCheckTimeout = 5 * time.Second
)

type options struct {
	logger          logging.Logger
	tracerProvider  tracing.Provider
	metricsProvider metrics.Provider
	minInterval     time.Duration
	checkTimeout    time.Duration
}

func newOptions(opts []Option) *options {
	o := &options{minInterval: DefaultMinInterval, checkTimeout: DefaultCheckTimeout}
	for _, opt := range opts {
		if opt != nil {
			opt(o)
		}
	}

	return o
}

// WithLogger attaches a logger, which is where a component going down or coming
// back is reported.
func WithLogger(logger logging.Logger) Option {
	return func(o *options) { o.logger = logger }
}

// WithTracerProvider attaches a tracer provider, giving each check its own span
// under the run that started it.
//
// A service that serves its probes from this module's HTTP server should not
// expect to see them: the probe paths are span-filtered there, deliberately, and
// a child span inherits its parent's sampling decision. The transitions still
// log and count, which is what an operator is alerting on anyway.
func WithTracerProvider(tracerProvider tracing.Provider) Option {
	return func(o *options) { o.tracerProvider = tracerProvider }
}

// WithMetricsProvider attaches a metrics provider for the transition counter and
// the down-component gauge.
func WithMetricsProvider(metricsProvider metrics.Provider) Option {
	return func(o *options) { o.metricsProvider = metricsProvider }
}

// WithPillars supplies logger, tracer provider, and metrics provider at once.
//
// Options apply in order, so a WithPillars followed by a narrower option wins
// for that component: WithPillars(p) then WithMetricsProvider(nil) leaves the
// registry traced and logged but unmetered.
func WithPillars(pillars *observability.Pillars) Option {
	return func(o *options) {
		o.logger, o.tracerProvider, o.metricsProvider = pillars.Deps()
	}
}

// WithMinInterval sets how long the results of one run are served to later
// callers before the checkers run again, measured from the end of the run. It is
// what keeps a flood of anonymous probes from becoming a flood of database pings.
//
// Zero runs the checkers for every call that does not overlap another; calls
// that do overlap share one run whatever the interval. A negative interval is an
// error from NewRegistry.
func WithMinInterval(d time.Duration) Option {
	return func(o *options) { o.minInterval = d }
}

// WithCheckTimeout sets how long each individual check may take before its
// component is reported down. A timeout that is not positive is an error from
// NewRegistry.
func WithCheckTimeout(d time.Duration) Option {
	return func(o *options) { o.checkTimeout = d }
}
