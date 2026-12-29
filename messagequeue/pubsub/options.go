package pubsub

import (
	"github.com/primandproper/primitives-go/v3/observability/logging"
	"github.com/primandproper/primitives-go/v3/observability/metrics"
	"github.com/primandproper/primitives-go/v3/observability/tracing"

	"google.golang.org/api/option"
)

// Option configures the providers this package constructs. The zero
// configuration works: absent observability deps are normalized downstream.
type Option func(*options)

type options struct {
	logger          logging.Logger
	tracerProvider  tracing.Provider
	metricsProvider metrics.Provider
	clientOptions   []option.ClientOption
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

// withClientOptions appends Google API client options to the ones the
// providers build their Pub/Sub client with. It is the test seam that points a
// provider at an emulator without the process-wide PUBSUB_EMULATOR_HOST, and it
// stays unexported: option.ClientOption is the Google SDK's type, and no vendor
// SDK type belongs in this package's exported API.
func withClientOptions(clientOptions ...option.ClientOption) Option {
	return func(o *options) { o.clientOptions = append(o.clientOptions, clientOptions...) }
}
