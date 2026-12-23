package posthog

import (
	"time"

	"github.com/primandproper/primitives-go/v3/observability/logging"
	"github.com/primandproper/primitives-go/v3/observability/metrics"
	"github.com/primandproper/primitives-go/v3/observability/tracing"

	"github.com/posthog/posthog-go"
)

// Option configures the FeatureFlagManager this package constructs. The zero
// configuration works: an absent logger logs nowhere, an absent tracer
// provider traces nowhere, an absent metrics provider records nothing, and an
// absent poll interval keeps the PostHog SDK's default.
type Option func(*options)

type options struct {
	logger          logging.Logger
	tracerProvider  tracing.Provider
	metricsProvider metrics.Provider
	pollInterval    *time.Duration
	// sdkConfigObserver is handed a copy of the SDK config the constructor is
	// about to build the client from. It is set only by withSDKConfigObserver,
	// which exists for this package's tests.
	sdkConfigObserver func(posthog.Config)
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
// evaluation.
func WithTracerProvider(tracerProvider tracing.Provider) Option {
	return func(o *options) { o.tracerProvider = tracerProvider }
}

// WithMetricsProvider attaches a metrics provider.
func WithMetricsProvider(metricsProvider metrics.Provider) Option {
	return func(o *options) { o.metricsProvider = metricsProvider }
}

// WithPollInterval sets how often the client fetches flag definitions from
// PostHog for local evaluation. Without it the SDK's default applies,
// currently five minutes.
//
// The interval must be positive. The SDK reads zero as "use the default", and
// does not check for a negative one, which would have it poll PostHog without
// pause; NewFeatureFlagManager reports either as ErrInvalidPollInterval rather
// than passing on a value the SDK would misread.
// A later WithPollInterval replaces an earlier one.
func WithPollInterval(interval time.Duration) Option {
	return func(o *options) { o.pollInterval = &interval }
}

// withSDKConfigObserver hands observer a copy of the SDK config the client is
// built from, which is how this package's tests see what reached the SDK. It
// receives the config by value, so it can read the config but not change it.
func withSDKConfigObserver(observer func(posthog.Config)) Option {
	return func(o *options) { o.sdkConfigObserver = observer }
}
