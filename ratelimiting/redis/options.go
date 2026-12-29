package redis

import (
	"github.com/primandproper/primitives-go/v3/clock"
	"github.com/primandproper/primitives-go/v3/observability/logging"
	"github.com/primandproper/primitives-go/v3/observability/metrics"
	"github.com/primandproper/primitives-go/v3/observability/tracing"
)

// Option configures the redis-backed rate limiter this package constructs.
// The zero configuration works: an absent metrics provider records nothing.
type Option func(*options)

type options struct {
	logger          logging.Logger
	tracerProvider  tracing.Provider
	metricsProvider metrics.Provider
	clock           clock.Clock
}

func newOptions(opts []Option) *options {
	cfg := &options{}
	for _, opt := range opts {
		if opt != nil {
			opt(cfg)
		}
	}

	if cfg.clock == nil {
		cfg.clock = clock.NewClock()
	}

	return cfg
}

// WithMetricsProvider attaches a metrics provider for the limiter's allowed,
// rejected, and error counters.
func WithMetricsProvider(metricsProvider metrics.Provider) Option {
	return func(o *options) { o.metricsProvider = metricsProvider }
}

// WithLogger attaches a logger.
func WithLogger(logger logging.Logger) Option {
	return func(o *options) { o.logger = logger }
}

// WithTracerProvider attaches a tracer provider, so the limiter's spans are
// children of the request that consulted it.
func WithTracerProvider(tracerProvider tracing.Provider) Option {
	return func(o *options) { o.tracerProvider = tracerProvider }
}

// WithClock supplies the clock Decision.ResetAt is expressed on. It has no part
// in limiting: the window is measured by Redis's own clock, so that replicas
// whose clocks disagree still enforce one limit.
func WithClock(c clock.Clock) Option {
	return func(o *options) { o.clock = c }
}
