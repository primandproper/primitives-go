package eventstreamcfg

import (
	"github.com/primandproper/primitives-go/v3/eventstream/sse"
	"github.com/primandproper/primitives-go/v3/observability"
	"github.com/primandproper/primitives-go/v3/observability/logging"
	"github.com/primandproper/primitives-go/v3/observability/metrics"
	"github.com/primandproper/primitives-go/v3/observability/tracing"
)

// Option configures how this package's constructors assemble their upgraders.
//
// The observability dependencies are options rather than parameters because
// every one of them is genuinely optional: an absent logger logs nowhere, an
// absent tracer provider traces nowhere, and an absent metrics provider records
// nothing. Requiring them positionally made a caller that wanted none of the
// three name all three anyway, usually as noops.
type Option func(*options)

// options collects what the options set.
type options struct {
	logger          logging.Logger
	tracerProvider  tracing.Provider
	metricsProvider metrics.Provider
	sseOptions      []sse.Option
}

// newOptions applies opts, ignoring nil entries.
func newOptions(opts []Option) *options {
	o := &options{}
	for _, opt := range opts {
		if opt != nil {
			opt(o)
		}
	}

	return o
}

// WithLogger attaches a logger. An absent logger logs nowhere.
func WithLogger(logger logging.Logger) Option {
	return func(o *options) { o.logger = logger }
}

// WithTracerProvider attaches a tracer provider, enabling spans on the
// instrumented operations. An absent tracer provider traces nowhere.
func WithTracerProvider(tracerProvider tracing.Provider) Option {
	return func(o *options) { o.tracerProvider = tracerProvider }
}

// WithMetricsProvider attaches a metrics provider, which counts the streams closed
// because their client fell too far behind. An absent provider records nothing.
func WithMetricsProvider(metricsProvider metrics.Provider) Option {
	return func(o *options) { o.metricsProvider = metricsProvider }
}

// WithPillars attaches a logger, tracer provider, and metrics provider in one go,
// for the common case where a caller has already built them together. A nil
// Pillars attaches nothing.
//
// It is applied in order with the individual options, so a caller can hand over
// its pillars and then override one of them.
func WithPillars(p *observability.Pillars) Option {
	return func(o *options) { o.logger, o.tracerProvider, o.metricsProvider = p.Deps() }
}

// WithSSEOptions passes options through to the SSE upgrader, for the settings
// SSE has no config field for — the reconnect delay, so far. It exists because
// Go allows one variadic per function and that slot belongs to this package's
// own Option.
//
// They are applied after the observability dependencies this package derives
// from its own options, so an sse.WithLogger named here replaces the one
// WithLogger produced. When another provider is selected they are ignored, as
// they are on NewBidirectionalEventStreamUpgrader, which cannot build SSE at
// all. Repeated calls accumulate.
func WithSSEOptions(opts ...sse.Option) Option {
	return func(o *options) { o.sseOptions = append(o.sseOptions, opts...) }
}
