package cookies

import (
	"github.com/primandproper/primitives-go/v3/clock"
	"github.com/primandproper/primitives-go/v3/observability/logging"
	"github.com/primandproper/primitives-go/v3/observability/tracing"
)

// Option configures the Manager this package constructs. The zero
// configuration works: an absent logger logs nowhere, an absent tracer provider
// traces nowhere, and an absent clock is the wall clock.
type Option func(*options)

type options struct {
	logger         logging.Logger
	tracerProvider tracing.Provider
	clock          clock.Clock
}

func newOptions(opts []Option) *options {
	cfg := &options{clock: clock.NewClock()}
	for _, opt := range opts {
		if opt != nil {
			opt(cfg)
		}
	}

	return cfg
}

// WithLogger attaches a logger.
//
// A decode failure is the one worth having: it means a cookie this deployment
// issued no longer verifies, which is a retired key or a forgery attempt, and
// neither is visible in a span nobody sampled.
func WithLogger(logger logging.Logger) Option {
	return func(o *options) { o.logger = logger }
}

// WithTracerProvider attaches a tracer provider, enabling spans on every
// operation.
func WithTracerProvider(tracerProvider tracing.Provider) Option {
	return func(o *options) { o.tracerProvider = tracerProvider }
}

// WithClock swaps the source of time a cookie is stamped with and its lifetime
// is measured against. A nil clock is ignored.
func WithClock(c clock.Clock) Option {
	return func(o *options) {
		if c != nil {
			o.clock = c
		}
	}
}
