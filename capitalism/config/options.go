package capitalismcfg

import (
	"github.com/primandproper/primitives-go/v3/capitalism/stripe"
	"github.com/primandproper/primitives-go/v3/observability"
	"github.com/primandproper/primitives-go/v3/observability/logging"
	"github.com/primandproper/primitives-go/v3/observability/metrics"
	"github.com/primandproper/primitives-go/v3/observability/tracing"
)

// Option configures how this package's constructors assemble what they build.
//
// The observability dependencies are options rather than parameters because
// every one of them is genuinely optional: an absent logger logs nowhere, an
// absent tracer provider traces nowhere, and an absent metrics provider records
// nothing. Requiring them positionally made a caller that wanted none of the
// three name all three anyway, usually as noops.
//
// The provider options are passthroughs, each applying only when the provider it
// names is the one built, so one wiring site can carry options for whichever
// provider a given deployment turns out to configure.
type Option func(*options)

// options collects what the options set.
type options struct {
	logger          logging.Logger
	tracerProvider  tracing.Provider
	metricsProvider metrics.Provider

	stripe []stripe.Option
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

// WithStripeOptions passes opts to the Stripe constructors, stripe.NewPaymentManager and
// stripe.NewUsageReporter, when the configured provider is Stripe; for any other provider
// they are ignored. stripe.WithHTTPClient is the one a deployment reaches for: without it,
// Stripe is called through stripe-go's own client instead of the caller's.
//
// They are applied after the observability this package passes down, so a Stripe-specific
// logger, tracer provider or metrics provider given here overrides the shared one.
func WithStripeOptions(opts ...stripe.Option) Option {
	return func(o *options) { o.stripe = append(o.stripe, opts...) }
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

// WithMetricsProvider attaches a metrics provider, enabling instruments on the
// money path. An absent metrics provider records nothing.
func WithMetricsProvider(metricsProvider metrics.Provider) Option {
	return func(o *options) { o.metricsProvider = metricsProvider }
}

// WithPillars attaches all three pillars in one go, for the common case where a
// caller has already built them together. A nil Pillars attaches nothing.
//
// It is applied in order with the individual options, so a caller can hand over
// its pillars and then override one of them.
func WithPillars(p *observability.Pillars) Option {
	return func(o *options) {
		o.logger, o.tracerProvider, o.metricsProvider = p.Deps()
	}
}

// stripeOptions is what the Stripe constructors are given: the shared observability first,
// then whatever WithStripeOptions carried, so the latter wins.
func (o *options) stripeOptions() []stripe.Option {
	return append([]stripe.Option{
		stripe.WithLogger(o.logger),
		stripe.WithTracerProvider(o.tracerProvider),
		stripe.WithMetricsProvider(o.metricsProvider),
	}, o.stripe...)
}
