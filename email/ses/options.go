package ses

import (
	"github.com/primandproper/primitives-go/v3/circuitbreaking"
	"github.com/primandproper/primitives-go/v3/observability/logging"
	"github.com/primandproper/primitives-go/v3/observability/metrics"
	"github.com/primandproper/primitives-go/v3/observability/tracing"
)

// Option configures the Emailer this package constructs. The zero
// configuration works: an absent logger logs nowhere, an absent tracer
// provider traces nowhere, an absent metrics provider records nothing, and an
// absent circuit breaker never trips.
type Option func(*options)

type options struct {
	logger          logging.Logger
	tracerProvider  tracing.Provider
	metricsProvider metrics.Provider
	circuitBreaker  circuitbreaking.CircuitBreaker
	client          SendEmailAPI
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

// WithTracerProvider attaches a tracer provider, enabling spans on every send.
func WithTracerProvider(tracerProvider tracing.Provider) Option {
	return func(o *options) { o.tracerProvider = tracerProvider }
}

// WithMetricsProvider attaches a metrics provider.
func WithMetricsProvider(metricsProvider metrics.Provider) Option {
	return func(o *options) { o.metricsProvider = metricsProvider }
}

// WithCircuitBreaker attaches the breaker every send consults and reports to.
// Without one, or with a nil one, sends are never refused.
func WithCircuitBreaker(circuitBreaker circuitbreaking.CircuitBreaker) Option {
	return func(o *options) { o.circuitBreaker = circuitBreaker }
}

// WithClient makes the Emailer send through client instead of an SES v2 client
// built from the AWS credential chain. A nil client is the same as none.
func WithClient(client SendEmailAPI) Option {
	return func(o *options) { o.client = client }
}
