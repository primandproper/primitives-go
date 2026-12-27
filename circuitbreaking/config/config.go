// Package circuitbreakingcfg builds a circuitbreaking.CircuitBreaker from
// configuration. There is one implementation and so no provider to name: what
// is configured here is the trip threshold, how long a tripped breaker refuses
// calls, and the breaker's identity.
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
	"math"
	"sync"
	"sync/atomic"
	"time"

	"github.com/primandproper/primitives-go/v3/circuitbreaking"
	"github.com/primandproper/primitives-go/v3/circuitbreaking/noop"
	"github.com/primandproper/primitives-go/v3/config"
	"github.com/primandproper/primitives-go/v3/errors"
	"github.com/primandproper/primitives-go/v3/observability/logging"
	"github.com/primandproper/primitives-go/v3/observability/metrics"

	"github.com/failsafe-go/failsafe-go/circuitbreaker"
	validation "github.com/go-ozzo/ozzo-validation/v4"
	"go.opentelemetry.io/otel/metric"
)

const (
	// DefaultName is what a breaker with no configured name is defaulted to. It
	// is a placeholder, not an identity: see NewCircuitBreaker.
	DefaultName = "UNKNOWN"

	// DefaultOpenDuration is how long a breaker configuring no OpenDuration
	// refuses calls after it trips.
	DefaultOpenDuration = 10 * time.Second

	// defaultErrorRate is the percentage of failures that trips a breaker
	// configuring none.
	defaultErrorRate = 50
	// defaultMinimumSampleThreshold is how many calls a breaker configuring no
	// threshold sees before it may trip.
	defaultMinimumSampleThreshold = 20

	// samplingWindow is the sliding window the error rate and the sample count
	// are both measured over.
	samplingWindow = 10 * time.Second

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

// Config configures a circuit breaker.
type Config struct {
	// Name is the breaker's identity in its logs and measurements.
	Name string `env:"NAME" json:"name,omitempty" yaml:"name,omitempty"`
	// ErrorRate is the percentage of failures, 0 to 100, that trips the breaker.
	// The measured rate is rounded to the nearest whole percent before it is
	// compared. Unset means 50.
	ErrorRate float64 `env:"ERROR_RATE" json:"circuitBreakerErrorPercentage,omitempty" yaml:"circuitBreakerErrorPercentage,omitempty"`
	// MinimumSampleThreshold is how many outcomes the breaker must have heard in
	// the last ten seconds before it may trip. Unset means 20.
	MinimumSampleThreshold uint64 `env:"MINIMUM_SAMPLE_THRESHOLD" json:"circuitBreakerMinimumOccurrenceThreshold,omitempty" yaml:"circuitBreakerMinimumOccurrenceThreshold,omitempty"`
	// OpenDuration is how long a tripped breaker refuses every call before it
	// admits a single trial call. Unset means DefaultOpenDuration.
	OpenDuration config.Duration `env:"OPEN_DURATION" json:"circuitBreakerOpenDuration,omitempty" yaml:"circuitBreakerOpenDuration,omitempty"`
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

	if cfg.OpenDuration == 0 {
		cfg.OpenDuration = config.Duration(DefaultOpenDuration)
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
		validation.Field(&resolved.OpenDuration, validation.Min(time.Duration(0))),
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

var _ circuitbreaking.CircuitBreaker = (*baseImplementation)(nil)

// baseImplementation is a failsafe-go breaker, plus the two things its
// standalone use leaves to the caller: counting failures, and recovering a trial
// call whose outcome was never reported.
type baseImplementation struct {
	breaker        circuitbreaker.CircuitBreaker[any]
	logger         logging.Logger
	trippedCounter metrics.Int64Counter
	failureCounter metrics.Int64Counter
	resetCounter   metrics.Int64Counter
	// halfOpenedAt is when the breaker last became half-open. Guarded by mu.
	halfOpenedAt time.Time
	addOptions   []metric.AddOption
	// transitions are the states entered since the last announcement. Guarded
	// by mu.
	transitions  []circuitbreaker.State
	openDuration time.Duration
	// awaitingLateTrial is whether a trial call was given up on and the breaker
	// has neither closed nor heard a failure since. Guarded by mu.
	awaitingLateTrial bool
	// mu makes "half-open for too long, so open it" one step. Without it, the
	// trial call's success could close the breaker in between, and the healthy
	// breaker would be opened.
	mu sync.Mutex
}

func (b *baseImplementation) Failed() {
	// Counted here because the library's failure listener only fires for calls
	// the library executes itself. Not logged: a failure is per-request, and a
	// dependency that is down produces one per attempt for as long as it stays
	// down. The trip is the event; these are the evidence for it.
	b.failureCounter.Add(context.Background(), 1, b.addOptions...)

	b.mu.Lock()
	b.awaitingLateTrial = false
	b.breaker.RecordFailure()
	b.unlockAndAnnounce()
}

func (b *baseImplementation) Succeeded() {
	b.mu.Lock()
	if b.awaitingLateTrial && b.breaker.IsOpen() {
		// The trial was slow, not lost. The library ignores an outcome recorded
		// while it is open, so without this a dependency whose calls all succeed,
		// but take longer than a trial is waited for, could stay refused forever.
		b.breaker.Close()
	} else {
		b.breaker.RecordSuccess()
	}
	b.unlockAndAnnounce()
}

// CanProceed takes the half-open breaker's one trial permit when it answers
// true, and the permit is held until an outcome is reported.
func (b *baseImplementation) CanProceed() bool {
	b.mu.Lock()

	admitted := b.breaker.TryAcquirePermit()
	if !admitted && b.trialAbandoned() {
		// The library has no way to return a permit without an outcome, so a
		// lost one would leave the breaker refusing forever. Opening it again
		// gets a fresh permit once OpenDuration has passed.
		b.breaker.Open()
		b.awaitingLateTrial = true
	}

	b.unlockAndAnnounce()

	return admitted
}

func (b *baseImplementation) CannotProceed() bool {
	return !b.CanProceed()
}

// trialAbandoned reports whether the breaker has been half-open for more than
// twice OpenDuration. The first outcome reported to a half-open breaker moves it
// to another state, so one that is still half-open has heard nothing. Callers
// hold mu.
func (b *baseImplementation) trialAbandoned() bool {
	// Subtracted rather than doubled, so a very long OpenDuration cannot overflow.
	return b.breaker.IsHalfOpen() && time.Since(b.halfOpenedAt)-b.openDuration > b.openDuration
}

// onStateChanged is the library's state listener. The library calls it on the
// goroutine that caused the change, which holds mu, so it only takes note;
// unlockAndAnnounce does the rest.
func (b *baseImplementation) onStateChanged(event circuitbreaker.StateChangedEvent) {
	switch event.NewState {
	case circuitbreaker.HalfOpenState:
		b.halfOpenedAt = time.Now()
	case circuitbreaker.ClosedState:
		b.awaitingLateTrial = false
	case circuitbreaker.OpenState:
	}

	b.transitions = append(b.transitions, event.NewState)
}

// unlockAndAnnounce releases mu, then counts and logs the state changes made
// while it was held. They wait for the lock to be released because a logger or
// an exporter may itself send through a client this breaker guards.
//
// This happens on the caller's goroutine, before its call into the breaker
// returns. There is no goroutine per breaker, so there is nothing to stop and
// the constructor's context ending does not end the telemetry.
func (b *baseImplementation) unlockAndAnnounce() {
	transitions := b.transitions
	b.transitions = nil
	b.mu.Unlock()

	ctx := context.Background()

	for _, state := range transitions {
		switch state {
		case circuitbreaker.OpenState:
			b.trippedCounter.Add(ctx, 1, b.addOptions...)
			// Logged, not just counted. A breaker tripping is the moment a
			// dependency stopped being usable and this process started
			// refusing work on its behalf, and reading that off a counter
			// means already suspecting it; the log line is what puts it in
			// front of whoever is reading the logs for another reason.
			b.logger.Info("circuit breaker tripped")
		case circuitbreaker.ClosedState:
			b.resetCounter.Add(ctx, 1, b.addOptions...)
			b.logger.Info("circuit breaker reset")
		case circuitbreaker.HalfOpenState:
			b.logger.Debug("circuit breaker is ready")
		}
	}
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

	trippedCounter, err := metricsProvider.NewInt64Counter(TrippedCounterName)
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

	b := &baseImplementation{
		logger:         logger,
		trippedCounter: trippedCounter,
		failureCounter: failureCounter,
		resetCounter:   resetCounter,
		addOptions:     options.addOptions(name),
		openDuration:   resolved.OpenDuration.Duration(),
	}

	b.breaker = circuitbreaker.NewBuilder[any]().
		// The library's rate is a fraction; ErrorRate is a percentage.
		WithFailureRateThreshold(resolved.ErrorRate/100, uint(min(resolved.MinimumSampleThreshold, math.MaxUint)), samplingWindow).
		WithDelay(b.openDuration).
		// Without this, a half-open breaker admits MinimumSampleThreshold trial
		// calls instead of one.
		WithSuccessThreshold(1).
		OnStateChanged(b.onStateChanged).
		Build()

	return b, nil
}
