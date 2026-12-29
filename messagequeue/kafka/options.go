package kafka

import (
	"context"
	"net"

	"github.com/primandproper/primitives-go/v3/observability/logging"
	"github.com/primandproper/primitives-go/v3/observability/metrics"
	"github.com/primandproper/primitives-go/v3/observability/tracing"
)

// Option configures the providers this package constructs. The zero
// configuration works: absent observability deps are normalized downstream.
type Option func(*options)

type options struct {
	logger          logging.Logger
	tracerProvider  tracing.Provider
	metricsProvider metrics.Provider
	dial            func(ctx context.Context, network, address string) (net.Conn, error)
	saslMechanism   SASLMechanism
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

// WithTracerProvider attaches a tracer provider.
func WithTracerProvider(tracerProvider tracing.Provider) Option {
	return func(o *options) { o.tracerProvider = tracerProvider }
}

// WithMetricsProvider attaches a metrics provider.
func WithMetricsProvider(metricsProvider metrics.Provider) Option {
	return func(o *options) { o.metricsProvider = metricsProvider }
}

// WithDialer supplies the function that opens connections to brokers, for a
// network path the default dialer does not know. Config's TLS and SASL settings
// still apply, on top of the connection it returns; a dialer that does its own
// TLS leaves Config.TLS off.
func WithDialer(dial func(ctx context.Context, network, address string) (net.Conn, error)) Option {
	return func(o *options) { o.dial = dial }
}

// WithSASLMechanism authenticates with a mechanism Config.SASL does not name,
// such as the AWS_MSK_IAM or OAUTHBEARER an MSK cluster with IAM requires. It
// replaces Config.SASL.
func WithSASLMechanism(mechanism SASLMechanism) Option {
	return func(o *options) { o.saslMechanism = mechanism }
}
