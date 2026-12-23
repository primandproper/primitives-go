// Package slog implements logging.Logger over the standard library's log/slog,
// emitting JSON to stdout, or to the writer WithWriter names.
//
// It is the backend with no third-party dependency behind it, which is most of
// the reason to choose it: the handler is the standard library's, so its output
// format and its performance are whatever the Go release provides. It is also
// the one with nothing to shut down — records go to the writer as they are written,
// so there is no buffer to flush and nothing is lost when a process exits
// abruptly. Collection is the deployment's problem rather than the process's.
//
// Source locations are attached only at debug level, and are resolved by walking
// the stack in this package so they point at the caller of Info, Debug, Warn, or
// Error rather than at this file — which is what a wrapper around slog otherwise
// reports for every line it emits. The walk passes over logging.Helper frames
// too, so a line logged through observability.PrepareAndLogError names the code
// that called it.
//
// log/slog has no named loggers, so logging.Logger's WithName is implemented as
// an attribute on the derived logger rather than as a name slog itself knows
// about.
package slog

import (
	"context"
	"log/slog"
	"net/http"
	"time"

	"github.com/primandproper/primitives-go/v3/observability/keys"
	"github.com/primandproper/primitives-go/v3/observability/logging"

	"go.opentelemetry.io/otel/trace"
)

var _ logging.Logger = (*Logger)(nil)

// Logger is the log/slog logging.Logger implementation. It is exported, and
// returned by NewSlogLogger, so a caller who has chosen slog can depend on that
// choice rather than on the interface every backend shares.
type Logger struct {
	requestIDFunc logging.RequestIDFunc
	logger        *slog.Logger
}

// NewSlogLogger builds a log/slog-backed Logger, writing to os.Stdout unless
// WithWriter names somewhere else. Every logger derived from it writes to the
// same place.
//
// slog's JSON handler serializes its writes, one lock shared by this logger and
// everything derived from it, so the writer sees one complete line per Write and
// need not be safe for concurrent use on this logger's account. Anything else
// writing to it is the caller's to coordinate.
func NewSlogLogger(lvl logging.Level, opts ...Option) *Logger {
	o := newOptions(opts)

	var level slog.Leveler
	switch lvl {
	case logging.DebugLevel:
		level = slog.LevelDebug
	case logging.InfoLevel:
		level = slog.LevelInfo
	case logging.WarnLevel:
		level = slog.LevelWarn
	case logging.ErrorLevel:
		level = slog.LevelError
	}

	handlerOptions := &slog.HandlerOptions{
		AddSource: lvl == logging.DebugLevel,
		Level:     level,
	}

	return &Logger{
		logger: slog.New(slog.NewJSONHandler(o.writer, handlerOptions)),
	}
}

// WithName is our obligatory contract fulfillment function.
// Slog doesn't support named loggers :( so we have this workaround.
func (l *Logger) WithName(name string) logging.Logger {
	l2 := l.logger.With(slog.String(logging.LoggerNameKey, name))
	return &Logger{requestIDFunc: l.requestIDFunc, logger: l2}
}

// SetRequestIDFunc sets the request ID retrieval function.
func (l *Logger) SetRequestIDFunc(f logging.RequestIDFunc) {
	if f != nil {
		l.requestIDFunc = f
	}
}

// logAt emits a record whose source PC points at the caller of the exported
// logging method rather than at this wrapper, or past it, to the caller of the
// logging.Helper that called it. Calling l.logger.Info/Debug/Warn/Error directly
// makes slog's AddSource attribute every line to this file.
func (l *Logger) logAt(level slog.Level, msg string, attrs ...slog.Attr) {
	ctx := context.Background()
	if !l.logger.Enabled(ctx, level) {
		return
	}

	// Skip the exported Info/Debug/Warn/Error method, and any logging.Helper
	// above it, so the PC is the code that asked for the record.
	r := slog.NewRecord(time.Now(), level, msg, logging.CallerPC(1))
	r.AddAttrs(attrs...)
	_ = l.logger.Handler().Handle(ctx, r) //nolint:errcheck // logging is best-effort
}

// Info satisfies our contract for the logging.Logger Info method.
func (l *Logger) Info(input string) {
	l.logAt(slog.LevelInfo, input)
}

// Debug satisfies our contract for the logging.Logger Debug method.
func (l *Logger) Debug(input string) {
	l.logAt(slog.LevelDebug, input)
}

// Warn satisfies our contract for the logging.Logger Warn method.
func (l *Logger) Warn(input string) {
	l.logAt(slog.LevelWarn, input)
}

// Error satisfies our contract for the logging.Logger Error method.
func (l *Logger) Error(whatWasHappeningWhenErrorOccurred string, err error) {
	if err != nil {
		l.logAt(slog.LevelError, whatWasHappeningWhenErrorOccurred, slog.Any("error", err))
		return
	}
	l.logAt(slog.LevelError, whatWasHappeningWhenErrorOccurred)
}

// Clone satisfies our contract for the logging.Logger WithValue method.
func (l *Logger) Clone() logging.Logger {
	l2 := l.logger.With()
	return &Logger{requestIDFunc: l.requestIDFunc, logger: l2}
}

// WithValue satisfies our contract for the logging.Logger WithValue method.
func (l *Logger) WithValue(key string, value any) logging.Logger {
	l2 := l.logger.With(slog.Any(key, value))
	return &Logger{requestIDFunc: l.requestIDFunc, logger: l2}
}

// WithValues satisfies our contract for the logging.Logger WithValues method.
func (l *Logger) WithValues(values map[string]any) logging.Logger {
	var l2 = l.logger.With()

	for key, val := range values {
		l2 = l2.With(slog.Any(key, val))
	}

	return &Logger{requestIDFunc: l.requestIDFunc, logger: l2}
}

// WithError satisfies our contract for the logging.Logger WithError method.
func (l *Logger) WithError(err error) logging.Logger {
	l2 := l.logger.With(slog.Any("error", err))
	return &Logger{requestIDFunc: l.requestIDFunc, logger: l2}
}

// WithSpan satisfies our contract for the logging.Logger WithSpan method.
func (l *Logger) WithSpan(span trace.Span) logging.Logger {
	si := logging.ExtractSpanInfo(span)

	l2 := l.logger.With(slog.String(keys.SpanIDKey, si.SpanID), slog.String(keys.TraceIDKey, si.TraceID))

	return &Logger{requestIDFunc: l.requestIDFunc, logger: l2}
}

func (l *Logger) attachRequestToLog(req *http.Request) *slog.Logger {
	ri := logging.ExtractRequestInfo(req, l.requestIDFunc)
	if req == nil {
		return l.logger
	}

	l2 := l.logger.With(slog.String(keys.RequestMethodKey, ri.Method))

	if ri.Path != "" {
		l2 = l2.With(slog.String("path", ri.Path))
	}
	if len(ri.QueryKeys) > 0 {
		l2 = l2.With(slog.Any(keys.URLQueryKeysKey, ri.QueryKeys))
	}
	if ri.RequestID != "" {
		l2 = l2.With(slog.String(keys.RequestIDKey, ri.RequestID))
	}

	return l2
}

// WithRequest satisfies our contract for the logging.Logger WithRequest method.
func (l *Logger) WithRequest(req *http.Request) logging.Logger {
	return &Logger{requestIDFunc: l.requestIDFunc, logger: l.attachRequestToLog(req)}
}

// WithResponse satisfies our contract for the logging.Logger WithResponse method.
func (l *Logger) WithResponse(res *http.Response) logging.Logger {
	l2 := l.logger.With()
	if res != nil {
		l2 = l.attachRequestToLog(res.Request).With(slog.Int(keys.ResponseStatusKey, res.StatusCode))
	}

	return &Logger{requestIDFunc: l.requestIDFunc, logger: l2}
}
