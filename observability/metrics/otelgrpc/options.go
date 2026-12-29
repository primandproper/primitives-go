package otelgrpc

import (
	"github.com/primandproper/primitives-go/v3/observability/logging"
)

// Option configures how NewMetricsProvider builds its provider.
type Option func(*options)

// options collects what the options set.
type options struct {
	logger      logging.Logger
	serviceName string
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

// WithServiceName names the service in the exported resource, and prefixes every
// instrument's name with it. Without one, instruments keep the names they were
// given.
func WithServiceName(serviceName string) Option {
	return func(o *options) { o.serviceName = serviceName }
}
