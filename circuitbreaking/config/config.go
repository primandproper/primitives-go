// Package circuitbreakingcfg builds a circuitbreaking.CircuitBreaker from
// configuration. There is one implementation and so no provider to name: what
// is configured here is the trip threshold and the breaker's identity.
//
// The name is the load-bearing field. It is the breaker's identity in every log
// line it writes and the value of the attribute on every counter it records, so
// an unnamed breaker gets a numbered placeholder — enough to keep two of them
// out of one series, and no help to whoever reads that series later. The
// instrument names are exported here for the dashboards that query them.
//
// EnsureCircuitBreaker is the other half of this package: it substitutes a noop
// for a nil breaker and says so through the caller's logger, because a
// component that believes it is protected and is not is exactly what
// circuitbreaking exists to prevent.
package circuitbreakingcfg

import (
	"context"
	"fmt"
	"sync/atomic"

	"github.com/primandproper/primitives-go/v3/circuitbreaking"
	"github.com/primandproper/primitives-go/v3/circuitbreaking/noop"
	"github.com/primandproper/primitives-go/v3/errors"
	"github.com/primandproper/primitives-go/v3/observability/logging"
	"github.com/primandproper/primitives-go/v3/observability/metrics"

	validation "github.com/go-ozzo/ozzo-validation/v4"
	circuit "github.com/rubyist/circuitbreaker"
	"go.opentelemetry.io/otel/metric"
)

const (
	// DefaultName is what a breaker with no configured name is defaulted to. It
	// is a placeholder, not an identity: see NewCircuitBreaker.
	DefaultName = "UNKNOWN"

	// defaultErrorRate is the percentage of failures that trips a breaker
	// configuring none.
	defaultErrorRate = 100
	// defaultMinimumSampleThreshold is how many calls a breaker configuring no
	// threshold sees before it may trip.
	defaultMinimumSampleThreshold = 20

	// The instruments every breaker records into. They do not carry the
	// breaker's name — that is NameAttributeKey — so that "how often is anything
	// tripping" is one series to read rather than one per breaker, and so a
	// breaker nobody named cannot create an instrument nobody expected.
	//
	// They are exported for the same reason the attribute key is: a dashboard
	// querying them has to spell them, and a constant is better than a string
	// repeated across a query builder and a test.
	TrippedCounterName = "circuit_breaker_tripped"
	FailedCounterName  = "circuit_breaker_failed"
	ResetCounterName   = "circuit_breaker_reset"
)

// unnamedBreakers numbers the breakers built without a name, so that two of them
// are two series instead of one.
var unnamedBreakers atomic.Uint64

type Config struct {
	Name                   string  `env:"NAME"                     json:"name,omitempty"                                     yaml:"name,omitempty"`
	ErrorRate              float64 `env:"ERROR_RATE"               json:"circuitBreakerErrorPercentage,omitempty"            yaml:"circuitBreakerErrorPercentage,omitempty"`
	MinimumSampleThreshold uint64  `env:"MINIMUM_SAMPLE_THRESHOLD" json:"circuitBreakerMinimumOccurrenceThreshold,omitempty" yaml:"circuitBreakerMinimumOccurrenceThreshold,omitempty"`
}

var _ validation.ValidatableWithContext = (*Config)(nil)

// WithDefaults returns a copy of cfg with every unset field given its default.
// It never modifies cfg.
func (cfg Config) WithDefaults() Config {
	if cfg.Name == "" {
		cfg.Name = DefaultName
	}

	if cfg.ErrorRate == 0 {
		cfg.ErrorRate = defaultErrorRate
	}

	if cfg.MinimumSampleThreshold == 0 {
		cfg.MinimumSampleThreshold = defaultMinimumSampleThreshold
	}

	return cfg
}

// ValidateWithContext validates cfg as a breaker would be built from it: with
// its defaults applied, so an unset field is never the failure.
func (cfg *Config) ValidateWithContext(ctx context.Context) error {
	resolved := cfg.WithDefaults()

	return validation.ValidateStructWithContext(ctx, &resolved,
		validation.Field(&resolved.Name, validation.Required),
		validation.Field(&resolved.ErrorRate, validation.Min(0.00), validation.Max(100.0)),
		validation.Field(&resolved.MinimumSampleThreshold),
	)
}

// identityFor returns the name a breaker records and logs under.
//
// A configured name is that name. An unconfigured one has been defaulted to the
// shared placeholder by WithDefaults, and two breakers nobody named are still
// two breakers — their trips summed together describe neither of them — so each
// gets an ordinal instead. The ordinal is not a name: it says only which unnamed
// breaker this process built first. It is an identity, which is what the shared
// placeholder was not.
func identityFor(configured string) string {
	if configured != DefaultName {
		return configured
	}

	return fmt.Sprintf("%s_%d", DefaultName, unnamedBreakers.Add(1))
}

// EnsureCircuitBreaker ensures a valid CircuitBreaker is made available.
//
// Substituting a noop is worth saying out loud — a component that believes it is
// protected and is not is the whole failure mode this package exists to prevent
// — so pass WithLogger and hear about it. It used to say so through a bare
// slog.Info, which meant a library writing to whatever the process had made
// global rather than to the logger the caller configured, in the format the
// caller configured it in.
func EnsureCircuitBreaker(breaker circuitbreaking.CircuitBreaker, opts ...Option) circuitbreaking.CircuitBreaker {
	if breaker == nil {
		logging.EnsureLogger(newOptions(opts).logger).Info("NOOP CircuitBreaker implementation in use.")

		return noop.NewCircuitBreaker()
	}

	return breaker
}

type baseImplementation struct {
	circuitBreaker *circuit.Breaker
}

func (b *baseImplementation) Failed() {
	b.circuitBreaker.Fail()
}

func (b *baseImplementation) Succeeded() {
	b.circuitBreaker.Success()
}

func (b *baseImplementation) CanProceed() bool {
	return b.circuitBreaker.Ready()
}

func (b *baseImplementation) CannotProceed() bool {
	return !b.circuitBreaker.Ready()
}

// NewCircuitBreaker provides a CircuitBreaker.
//
// Name it. A breaker's name is its identity in every measurement it records and
// every line it logs, and an unnamed one gets a numbered placeholder — enough to
// keep two of them from adding into the same series, and no help at all to
// whoever is looking at the series later.
//
// It is a free function and not also a method on Config. Two exported names
// for one behavior is two places for a caller to read a different contract,
// and this is the spelling every sibling seam's constructor uses.
func NewCircuitBreaker(ctx context.Context, cfg *Config, opts ...Option) (circuitbreaking.CircuitBreaker, error) {
	if cfg == nil {
		return nil, errors.ErrNilInputParameter
	}

	options := newOptions(opts)

	// Everything below reads the defaulted copy and never cfg itself: the
	// caller's config is theirs, and one config shared by several breakers —
	// partitionedcfg builds one per key from the same Base — must not be written
	// to by each of them.
	resolved := cfg.WithDefaults()

	if err := resolved.ValidateWithContext(ctx); err != nil {
		return nil, errors.Wrap(err, "validating circuit breaker config")
	}

	name := identityFor(resolved.Name)

	logger := logging.EnsureLogger(options.logger).WithValue("circuit_breaker", name)

	metricsProvider := metrics.EnsureMetricsProvider(options.metricsProvider)

	brokenCounter, err := metricsProvider.NewInt64Counter(TrippedCounterName)
	if err != nil {
		return nil, err
	}

	failureCounter, err := metricsProvider.NewInt64Counter(FailedCounterName)
	if err != nil {
		return nil, err
	}

	resetCounter, err := metricsProvider.NewInt64Counter(ResetCounterName)
	if err != nil {
		return nil, err
	}

	cb := circuit.NewBreakerWithOptions(&circuit.Options{
		ShouldTrip: func(cb *circuit.Breaker) bool {
			// cb.ErrorRate() is a fraction (0.9 == 90%); cfg.ErrorRate is a percentage
			// (0–100), so convert before comparing or any configured rate >1 is unreachable.
			return uint64(cb.Failures()+cb.Successes()) >= resolved.MinimumSampleThreshold && cb.ErrorRate() >= resolved.ErrorRate/100.0
		},
		WindowTime:    circuit.DefaultWindowTime,
		WindowBuckets: circuit.DefaultWindowBuckets,
	})

	events := cb.Subscribe()

	go handleCircuitBreakerEvents(ctx, logger, events, failureCounter, resetCounter, brokenCounter, options.addOptions(name)...)

	return &baseImplementation{
		circuitBreaker: cb,
	}, nil
}

func handleCircuitBreakerEvents(
	ctx context.Context,
	logger logging.Logger,
	events <-chan circuit.BreakerEvent,
	failureCounter,
	resetCounter,
	brokenCounter metrics.Int64Counter,
	addOptions ...metric.AddOption,
) {
	// Exit when the caller's context is canceled so this goroutine doesn't leak for
	// the life of the process (one per breaker). The breaker's event channel is
	// buffered and drops on overflow, so abandoning it here is safe.
	for {
		select {
		case <-ctx.Done():
			return
		case be, ok := <-events:
			if !ok {
				return
			}
			switch be {
			case circuit.BreakerTripped:
				brokenCounter.Add(ctx, 1, addOptions...)
				// Logged, not just counted. A breaker tripping is the moment a
				// dependency stopped being usable and this process started
				// refusing work on its behalf, and reading that off a counter
				// means already suspecting it; the log line is what puts it in
				// front of whoever is reading the logs for another reason.
				logger.Info("circuit breaker tripped")
			case circuit.BreakerReset:
				resetCounter.Add(ctx, 1, addOptions...)
				logger.Info("circuit breaker reset")
			case circuit.BreakerFail:
				// Not logged: a failure is per-request, and a dependency that is
				// down produces one per attempt for as long as it stays down.
				// The trip above is the event; these are the evidence for it.
				failureCounter.Add(ctx, 1, addOptions...)
			case circuit.BreakerReady:
				logger.Debug("circuit breaker is ready")
			}
		}
	}
}
