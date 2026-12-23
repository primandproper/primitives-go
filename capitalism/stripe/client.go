package stripe

import (
	"fmt"
	"net/http"

	platformerrors "github.com/primandproper/primitives-go/v3/errors"
	"github.com/primandproper/primitives-go/v3/observability/logging"

	"github.com/stripe/stripe-go/v87"
)

// newAPIClient builds the stripe-go client the outbound operations call through.
//
// Its backends are built here rather than left to stripe-go's defaults, because the
// defaults are package globals: a client initialized without backends shares one
// *http.Client with every other stripe-go caller in the process, and logs through a
// logger of its own that writes to stderr. Built here, requests go through the
// caller's HTTP client when one was given, and what stripe-go has to say goes to the
// caller's logger.
func newAPIClient(apiKey string, httpClient *http.Client, logger logging.Logger) *stripe.Client {
	return stripe.NewClient(apiKey, stripe.WithBackends(stripe.NewBackendsWithConfig(&stripe.BackendConfig{
		// Nil leaves stripe-go to its own client, which is what a caller who named none
		// asked for.
		HTTPClient:    httpClient,
		LeveledLogger: &leveledLogger{logger: logging.EnsureLogger(logger)},
	})))
}

// leveledLogger is stripe-go's logging interface over this module's logger.
//
// stripe-go logs every request it makes at info, which is detail about one HTTP call
// rather than about the operation that made it — the operation has its own span and
// its own log line — so info is demoted to debug here.
type leveledLogger struct {
	logger logging.Logger
}

var _ stripe.LeveledLoggerInterface = (*leveledLogger)(nil)

// Debugf implements stripe.LeveledLoggerInterface.
func (l *leveledLogger) Debugf(format string, v ...any) {
	l.logger.Debug(fmt.Sprintf(format, v...))
}

// Infof implements stripe.LeveledLoggerInterface.
func (l *leveledLogger) Infof(format string, v ...any) {
	l.logger.Debug(fmt.Sprintf(format, v...))
}

// Warnf implements stripe.LeveledLoggerInterface.
func (l *leveledLogger) Warnf(format string, v ...any) {
	l.logger.Warn(fmt.Sprintf(format, v...))
}

// Errorf implements stripe.LeveledLoggerInterface.
func (l *leveledLogger) Errorf(format string, v ...any) {
	l.logger.Error("stripe client", platformerrors.New(fmt.Sprintf(format, v...)))
}
