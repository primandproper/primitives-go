package otelgrpc

import (
	"github.com/primandproper/primitives-go/v3/observability/logging"
)

// Option configures the Logger NewOtelSlogLogger builds. The zero configuration
// reads request IDs from the request's context.
type Option func(*options)

type options struct {
	requestIDFunc logging.RequestIDFunc
}

// newOptions applies opts in order, ignoring nil entries.
func newOptions(opts []Option) *options {
	o := &options{}
	for _, opt := range opts {
		if opt != nil {
			opt(o)
		}
	}

	return o
}

// WithRequestIDFunc sets how WithRequest and WithResponse find a request's ID,
// for this logger and every one derived from it. A nil f, like no option at
// all, means the ID the routing backends' middleware put in the request's
// context.
func WithRequestIDFunc(f logging.RequestIDFunc) Option {
	return func(o *options) { o.requestIDFunc = f }
}
