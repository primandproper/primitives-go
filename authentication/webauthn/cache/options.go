package cache

import (
	platformerrors "github.com/primandproper/primitives-go/v3/errors"
	"github.com/primandproper/primitives-go/v3/observability/logging"
	"github.com/primandproper/primitives-go/v3/observability/tracing"
)

// ErrNilCache indicates NewSessionStore was called without a cache. It wraps
// errors.ErrNilInputParameter, so a caller may check either.
var ErrNilCache = platformerrors.Wrap(platformerrors.ErrNilInputParameter, "nil webauthn session cache")

type (
	// Option configures the store at construction.
	//
	// There is no WithMetricsProvider. Every count worth having here describes
	// what a ceremony meant — begun, finished, refused — and only the relying
	// party knows that; this layer would count round trips the cache provider
	// already counts.
	Option func(*options)

	options struct {
		logger         logging.Logger
		tracerProvider tracing.Provider
		ownsCache      bool
	}
)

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

// WithOwnedCache hands the store its cache to close: Close closes it.
//
// It is for a caller that builds the cache solely for this store and keeps no
// handle of its own, which is what webauthncfg.NewSessionStore does. Without it
// the cache stays its builder's to close, since it may be shared.
func WithOwnedCache() Option {
	return func(o *options) { o.ownsCache = true }
}

// WithLogger attaches a logger. An absent logger logs nowhere.
func WithLogger(logger logging.Logger) Option {
	return func(o *options) { o.logger = logger }
}

// WithTracerProvider attaches a tracer provider. An absent one traces nowhere.
func WithTracerProvider(tracerProvider tracing.Provider) Option {
	return func(o *options) { o.tracerProvider = tracerProvider }
}
