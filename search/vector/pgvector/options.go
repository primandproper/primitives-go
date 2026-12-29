package pgvector

import (
	"github.com/primandproper/primitives-go/v3/observability/logging"
	"github.com/primandproper/primitives-go/v3/observability/metrics"
	"github.com/primandproper/primitives-go/v3/observability/tracing"
)

// Option configures the index this package constructs. The zero
// configuration works: an absent logger logs nowhere, an absent tracer
// provider traces nowhere, and an absent metrics provider records nothing.
type Option func(*options)

type options struct {
	logger          logging.Logger
	tracerProvider  tracing.Provider
	metricsProvider metrics.Provider
	createSchema    bool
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

// WithTracerProvider attaches a tracer provider, enabling spans on every
// operation.
func WithTracerProvider(tracerProvider tracing.Provider) Option {
	return func(o *options) { o.tracerProvider = tracerProvider }
}

// WithMetricsProvider attaches a metrics provider for the package's counters
// and histograms.
func WithMetricsProvider(metricsProvider metrics.Provider) Option {
	return func(o *options) { o.metricsProvider = metricsProvider }
}

// WithCreateSchema makes NewIndexManager run the statements Schema renders before it
// verifies them: CREATE EXTENSION, CREATE TABLE and CREATE INDEX, each IF NOT EXISTS.
//
// It is for tests and local development. A deployed service puts them in its own
// migrations, where a change of dimension or metric is a migration too. This option
// does not make that change: it leaves an existing table as it is, and construction
// then fails with vectorsearch.ErrIndexMismatch.
func WithCreateSchema() Option {
	return func(o *options) { o.createSchema = true }
}
