package totp

import (
	"github.com/primandproper/primitives-go/v3/clock"
	"github.com/primandproper/primitives-go/v3/observability/logging"
	"github.com/primandproper/primitives-go/v3/observability/tracing"
)

// Option configures the Verifier and the Generator this package constructs. The
// zero configuration works: an absent logger logs nowhere, an absent tracer
// provider traces nowhere, and an absent clock is the wall clock.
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
// Worth setting. A failed second factor is a security-relevant event — it is
// what a credential-stuffing run looks like once the password has already
// worked — and without a logger the only trace it leaves is whatever the caller
// chooses to do with the returned sentinel.
func WithLogger(logger logging.Logger) Option {
	return func(o *options) { o.logger = logger }
}

// WithTracerProvider attaches a tracer provider, enabling spans on every
// operation.
func WithTracerProvider(tracerProvider tracing.Provider) Option {
	return func(o *options) { o.tracerProvider = tracerProvider }
}

// WithClock swaps the clock the Verifier derives the current step from. The
// Generator reads no time and ignores it. A nil clock is ignored.
func WithClock(c clock.Clock) Option {
	return func(o *options) {
		if c != nil {
			o.clock = c
		}
	}
}
