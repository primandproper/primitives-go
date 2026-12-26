package httprouter

import (
	"github.com/primandproper/primitives-go/v3/observability/logging"
	"github.com/primandproper/primitives-go/v3/observability/metrics"
	"github.com/primandproper/primitives-go/v3/observability/tracing"
)

// Option configures the backend this package constructs. The zero
// configuration works: an absent logger logs nowhere, an absent tracer
// provider traces nowhere, and an absent metrics provider records nothing.
type Option func(*options)

type options struct {
	logger          logging.Logger
	tracerProvider  tracing.Provider
	metricsProvider metrics.Provider

	trustedProxyHops int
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
// request.
func WithTracerProvider(tracerProvider tracing.Provider) Option {
	return func(o *options) { o.tracerProvider = tracerProvider }
}

// WithMetricsProvider attaches a metrics provider, enabling request metrics.
func WithMetricsProvider(metricsProvider metrics.Provider) Option {
	return func(o *options) { o.metricsProvider = metricsProvider }
}

// WithTrustedProxyHops sets how many proxies in front of the server append to
// X-Forwarded-For. The client address is then that many entries from the right
// of the header, and requests carry it as RemoteAddr. The default is 0, which
// ignores forwarding headers and leaves RemoteAddr as the connection's peer
// address; a negative count means the same. See the routing package's docs for
// choosing a value.
func WithTrustedProxyHops(hops int) Option {
	return func(o *options) { o.trustedProxyHops = hops }
}
