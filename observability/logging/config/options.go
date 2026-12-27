package loggingcfg

import (
	"github.com/primandproper/primitives-go/v3/observability/logging"
)

// Option configures how NewLogger assembles its logger.
//
// There is no WithPillars here, and there cannot be: the observability package
// that defines Pillars imports this one in order to build them. There is no
// WithLogger either, because the logger is what this package builds.
type Option func(*options)

// options collects what the options set.
type options struct {
	requestIDFunc logging.RequestIDFunc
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

// WithRequestIDFunc sets how the logger, and every one derived from it, finds a
// request's ID. A nil f, like no option at all, means the ID the routing
// backends' middleware put in the request's context.
func WithRequestIDFunc(f logging.RequestIDFunc) Option {
	return func(o *options) { o.requestIDFunc = f }
}
