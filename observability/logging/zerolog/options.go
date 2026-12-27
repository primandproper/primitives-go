package zerolog

import (
	"io"
	"os"

	"github.com/primandproper/primitives-go/v3/observability/logging"
)

// Option configures the Logger NewZerologLogger builds. The zero configuration
// writes to os.Stdout and reads request IDs from the request's context.
type Option func(*options)

type options struct {
	writer        io.Writer
	requestIDFunc logging.RequestIDFunc
}

// newOptions applies opts in order and then resolves an absent writer to
// os.Stdout, so a later WithWriter(nil) undoes an earlier WithWriter rather
// than being ignored.
func newOptions(opts []Option) *options {
	o := &options{}
	for _, opt := range opts {
		if opt != nil {
			opt(o)
		}
	}

	if o.writer == nil {
		o.writer = os.Stdout
	}

	return o
}

// WithWriter sets where the logger writes its JSON lines, for a program whose
// stdout is not a log sink: a CLI whose stdout is its output, or an app with no
// terminal that logs to a file. Opening, placing and rotating that file are the
// caller's. A nil writer means os.Stdout.
//
// zerolog does not serialize its writes; see NewZerologLogger.
func WithWriter(w io.Writer) Option {
	return func(o *options) { o.writer = w }
}

// WithRequestIDFunc sets how WithRequest and WithResponse find a request's ID,
// for this logger and every one derived from it. A nil f, like no option at
// all, means the ID the routing backends' middleware put in the request's
// context.
func WithRequestIDFunc(f logging.RequestIDFunc) Option {
	return func(o *options) { o.requestIDFunc = f }
}
