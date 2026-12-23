package posthog

import (
	"time"

	"github.com/primandproper/primitives-go/v3/observability/logging"
	"github.com/primandproper/primitives-go/v3/observability/metrics"
	"github.com/primandproper/primitives-go/v3/observability/tracing"

	"github.com/posthog/posthog-go"
)

// Option configures the EventReporter this package constructs. The zero
// configuration works: an absent logger logs nowhere, an absent tracer
// provider traces nowhere, an absent metrics provider records nothing, and an
// absent delivery setting keeps the PostHog SDK's default.
type Option func(*options)

type options struct {
	logger          logging.Logger
	tracerProvider  tracing.Provider
	metricsProvider metrics.Provider
	flushInterval   *time.Duration
	batchSize       *int
	// sdkConfigObserver is handed a copy of the SDK config the constructor is
	// about to build the client from. It is set only by withSDKConfigObserver,
	// which exists for this package's tests.
	sdkConfigObserver func(posthog.Config)
	endpoint          string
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

// WithTracerProvider attaches a tracer provider, enabling spans on every event.
func WithTracerProvider(tracerProvider tracing.Provider) Option {
	return func(o *options) { o.tracerProvider = tracerProvider }
}

// WithMetricsProvider attaches a metrics provider.
func WithMetricsProvider(metricsProvider metrics.Provider) Option {
	return func(o *options) { o.metricsProvider = metricsProvider }
}

// WithEndpoint sets the PostHog ingestion host, for EU Cloud
// (https://eu.posthog.com) or a self-hosted instance. Empty, or not given at
// all, means PostHog US Cloud. A later WithEndpoint replaces an earlier one.
func WithEndpoint(endpoint string) Option {
	return func(o *options) { o.endpoint = endpoint }
}

// WithFlushInterval sets how often the client flushes its buffer to PostHog
// when the buffer has not already filled a batch. Without it the SDK's default
// applies, currently five seconds.
//
// The interval must be positive. The SDK reads zero as "use the default" and
// refuses a negative one, so NewEventReporter reports either as
// ErrInvalidFlushInterval rather than passing on a value it would misread.
// A later WithFlushInterval replaces an earlier one.
func WithFlushInterval(interval time.Duration) Option {
	return func(o *options) { o.flushInterval = &interval }
}

// WithBatchSize sets the most events the client sends to PostHog in one
// request; a full batch is flushed without waiting for the flush interval.
// Without it the SDK's default applies, currently 250. PostHog still limits
// each request to 500KB, whatever the batch size.
//
// The size must be positive. The SDK reads zero as "use the default" and
// refuses a negative one, so NewEventReporter reports either as
// ErrInvalidBatchSize rather than passing on a value it would misread.
// A later WithBatchSize replaces an earlier one.
func WithBatchSize(size int) Option {
	return func(o *options) { o.batchSize = &size }
}

// withSDKConfigObserver hands observer a copy of the SDK config the client is
// built from, which is how this package's tests see what reached the SDK. It
// receives the config by value, so it can read the config but not change it.
func withSDKConfigObserver(observer func(posthog.Config)) Option {
	return func(o *options) { o.sdkConfigObserver = observer }
}
