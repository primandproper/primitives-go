package stripe

import (
	"net/http"

	"github.com/primandproper/primitives-go/v3/observability/logging"
	"github.com/primandproper/primitives-go/v3/observability/metrics"
	"github.com/primandproper/primitives-go/v3/observability/tracing"
)

// Option configures the PaymentManager and UsageReporter this package
// constructs. The zero configuration works: an absent logger logs nowhere, an
// absent tracer provider traces nowhere, an absent metrics provider records
// nothing, and an absent HTTP client leaves stripe-go to its own.
type Option func(*options)

type options struct {
	logger          logging.Logger
	tracerProvider  tracing.Provider
	metricsProvider metrics.Provider
	httpClient      *http.Client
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
// operation.
func WithTracerProvider(tracerProvider tracing.Provider) Option {
	return func(o *options) { o.tracerProvider = tracerProvider }
}

// WithMetricsProvider attaches a metrics provider, enabling instruments on the
// money path. An absent metrics provider records nothing.
func WithMetricsProvider(metricsProvider metrics.Provider) Option {
	return func(o *options) { o.metricsProvider = metricsProvider }
}

// WithHTTPClient makes every request to Stripe's API go through client, so the
// timeouts, transport, tracing and circuit breaking a deployment puts on its
// outbound HTTP apply to Stripe as they do to every other vendor.
//
// It is an option rather than a parameter, unlike the email and SMS providers'
// client, because half of what this package builds never calls out: a
// PaymentManager that only verifies webhooks has no use for one, and requiring
// it would make every webhook-only deployment name a client it does not use.
// An absent client leaves stripe-go to the one it builds for itself, which
// times out after 80 seconds and knows nothing of the caller's transport.
func WithHTTPClient(client *http.Client) Option {
	return func(o *options) { o.httpClient = client }
}
