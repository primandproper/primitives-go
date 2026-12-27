package retrycfg

import (
	"context"
	"errors"
	"fmt"
	"math"
	"time"

	"github.com/primandproper/primitives-go/v3/clock"
	platformerrors "github.com/primandproper/primitives-go/v3/errors"
	"github.com/primandproper/primitives-go/v3/observability"
	"github.com/primandproper/primitives-go/v3/observability/metrics"
	"github.com/primandproper/primitives-go/v3/retry"

	"go.opentelemetry.io/otel/metric"
)

// serviceName scopes this package's spans, logger, and instrument names.
const serviceName = "retry"

// Span and log attribute keys.
const (
	attemptsKey    = "retry.attempts"
	maxAttemptsKey = "retry.max_attempts"
	delayKey       = "retry.delay"
	exhaustedKey   = "retry.exhausted"
)

// DelayFor returns the backoff before attempt, which is 1-indexed: attempt 1 is
// the first retry and waits InitialDelay. The delay grows by Multiplier per
// attempt and is capped at MaxDelay. An attempt below 1 is treated as 1.
//
// It exists because not every caller can retry by sleeping. Execute owns its
// loop and can wait in place; a worker that persists "try again at T" into a
// row cannot, because the wait has to survive the process. Both want the same
// schedule, and computing it twice is how the two quietly stop agreeing.
//
// Jitter is deliberately not applied here. Sleeping and scheduling want
// different distributions — a loop that sleeps in place wants retry.Equal to
// keep a floor under each wait, while a fleet writing wake-up times may want
// retry.Full to spread them — so the shared part is the schedule and the caller
// decides how to perturb it. ScheduledDelayFor applies cfg.Jitter to it, for
// callers that cannot sleep.
//
// cfg's defaults are applied here, so a zero Config schedules the documented
// backoff rather than none. cfg is not validated here: DelayFor runs once per
// attempt and has no error to return, and by then the operation it paces has
// already failed. Validate cfg where it is loaded. A Config embedded by value in
// a larger one needs
//
//	validation.Field(&parent.Backoff, validation.By(func(any) error {
//		return parent.Backoff.ValidateWithContext(ctx)
//	}))
//
// in the parent's ValidateWithContext: Config validates on its pointer, and
// ozzo hands a bare validation.Field(&parent.Backoff) the struct value, which
// it skips without an error. An unvalidated negative delay or Multiplier below
// 1 is used as given, so the waits are zero or shrink toward zero.
func DelayFor(cfg Config, attempt uint) time.Duration {
	cfg = cfg.WithDefaults()

	if attempt < 1 {
		attempt = 1
	}

	delay := float64(cfg.InitialDelay) * math.Pow(cfg.Multiplier, float64(attempt-1))

	// Equal counts as over: a float64 holds a long delay only approximately, so
	// a delay equal to a MaxDelay that was rounded up is longer than MaxDelay.
	if maxDelay := float64(cfg.MaxDelay); delay >= maxDelay {
		return cfg.MaxDelay.Duration()
	}

	return time.Duration(delay)
}

// minScheduledDelay floors a scheduled wait. A full-jittered delay can land
// arbitrarily close to zero, and a row that becomes claimable immediately spins
// against the same failure rather than waiting out whatever caused it.
const minScheduledDelay = time.Millisecond

// ScheduledDelayFor returns the delay before the next attempt for a caller that
// writes a wake-up timestamp instead of sleeping.
//
// The schedule is DelayFor's, so a persisted retry and a retry.Policy grow their
// delays identically from the same Config, and cfg.Jitter perturbs both. What
// differs is that the wait survives a process restart, because it is a column
// rather than a goroutine.
//
// JitterFull is worth setting where several workers share one table: spreading
// their next attempts across the whole window is what keeps them from
// re-colliding on every round after one contended claim. The millisecond floor is
// what makes that safe for a caller who cannot sleep off a near-zero draw.
//
// attempt is 1-indexed and signed because it usually arrives as a column: a
// value below 1, negative included, is treated as the first attempt rather than
// wrapping into an enormous exponent.
//
// As with DelayFor, cfg's defaults are applied but cfg is not validated; the
// millisecond floor keeps an invalid schedule from becoming an immediate
// retry, not from becoming a fast one. A Jitter that names no strategy is treated
// as JitterEqual.
func ScheduledDelayFor(cfg Config, attempt int) time.Duration {
	if attempt < 1 {
		attempt = 1
	}

	return cfg.jitter(nil).AtLeast(minScheduledDelay)(DelayFor(cfg, uint(attempt)))
}

// jitter returns the strategy cfg.Jitter names, drawing from r. Anything
// validation would refuse gets the default, so that a caller which skipped it
// still spreads its retries.
func (cfg *Config) jitter(r retry.Rand) retry.Jitter {
	switch cfg.Jitter {
	case JitterNone:
		return retry.None
	case JitterFull:
		return retry.Full(r)
	default:
		return retry.Equal(r)
	}
}

var _ retry.Policy = (*ExponentialBackoffPolicy)(nil)

// ExponentialBackoffPolicy retries with exponential backoff, jittered as
// Config.Jitter says. It is what NewExponentialBackoffPolicy returns, so a caller
// who has chosen this schedule can depend on that choice rather than on the
// Policy seam every schedule shares.
type ExponentialBackoffPolicy struct {
	o11y  observability.Observer
	clock clock.Clock

	attemptCounter    metrics.Int64Counter
	exhaustionCounter metrics.Int64Counter
	jitter            retry.Jitter
	// retryIf is nil when every error is worth another attempt.
	retryIf func(error) bool

	addOptions []metric.AddOption

	config Config
}

// NewExponentialBackoffPolicy returns a Policy that retries with exponential
// backoff.
//
// Name it. A Config is embedded in most of the packages here that talk over a
// network, so a deployment runs many of these at once and an unnamed one's
// attempts land in the same counter as everyone else's.
//
// cfg's defaults are applied and the result validated, so the zero Config is
// the documented schedule and a negative delay or a shrinking multiplier is an
// error.
func NewExponentialBackoffPolicy(cfg Config, opts ...Option) (*ExponentialBackoffPolicy, error) {
	cfg = cfg.WithDefaults()

	if err := cfg.validate(); err != nil {
		return nil, platformerrors.Wrap(err, "validating retry config")
	}

	o := newOptions(opts)

	name := serviceName
	if o.name != "" {
		name = serviceName + "_" + o.name
	}

	p := &ExponentialBackoffPolicy{
		config:     cfg,
		clock:      o.clock,
		jitter:     cfg.jitter(o.rand),
		retryIf:    o.retryIf,
		o11y:       observability.NewObserver(name, o.logger, o.tracerProvider),
		addOptions: o.addOptions(),
	}

	mp := metrics.EnsureMetricsProvider(o.metricsProvider)

	var err error
	if p.attemptCounter, err = mp.NewInt64Counter(serviceName + "_attempts"); err != nil {
		return nil, platformerrors.Wrap(err, "creating retry attempt counter")
	}

	// The number that says a service is spending its latency budget on retries
	// rather than on work. Attempts alone cannot: a loop that succeeds on its
	// second try and one that fails on its third both report attempts, and only
	// one of them is a problem.
	if p.exhaustionCounter, err = mp.NewInt64Counter(serviceName + "_exhaustions"); err != nil {
		return nil, platformerrors.Wrap(err, "creating retry exhaustion counter")
	}

	return p, nil
}

// Execute runs the operation, retrying on failure up to MaxAttempts times.
//
// An operation that never succeeds comes back as a retry.ExhaustedError
// carrying the number of attempts that produced it. The last error is still in
// the chain, so everything a caller could match against before still matches;
// what is new is that the caller can also tell "this failed" from "this failed
// five times over four seconds".
//
// An error carrying a delay hint (see retry.HintedDelay) makes the next wait at
// least that long, up to MaxDelay.
//
// A loop its context stopped returns an error matching both the context's error
// and the last one the operation returned, so a caller can tell "gave up" from
// "was told to stop" without losing why the work was failing.
func (e *ExponentialBackoffPolicy) Execute(ctx context.Context, operation func(ctx context.Context) error) error {
	ctx, op := e.o11y.Begin(ctx)
	defer op.End()

	op.SpanOnly(maxAttemptsKey, e.config.MaxAttempts)

	var (
		lastErr  error
		attempts uint
	)

	for attempt := uint(0); attempt < e.config.MaxAttempts; attempt++ {
		select {
		case <-ctx.Done():
			op.SpanOnly(attemptsKey, attempts)

			return stopped(ctx.Err(), lastErr)
		default:
		}

		attempts++
		e.attemptCounter.Add(ctx, 1, e.addOptions...)

		lastErr = operation(ctx)
		if lastErr == nil {
			op.SpanOnly(attemptsKey, attempts)

			return nil
		}

		// A canceled/expired loop context or an explicitly non-retryable error can
		// never be resolved by another attempt — return immediately instead of
		// sleeping and burning the remaining attempts. Neither is exhaustion: the
		// loop stopped for a reason of its own rather than for want of attempts.
		if retry.IsTerminal(ctx, lastErr) {
			op.SpanOnly(attemptsKey, attempts)

			return stopped(ctx.Err(), lastErr)
		}

		if e.retryIf != nil && !e.retryIf(lastErr) {
			op.SpanOnly(attemptsKey, attempts)

			return lastErr
		}

		if attempt == e.config.MaxAttempts-1 {
			break
		}

		if err := e.wait(ctx, op, attempt, lastErr); err != nil {
			op.SpanOnly(attemptsKey, attempts)

			return stopped(err, lastErr)
		}
	}

	return e.exhausted(ctx, op, attempts, lastErr)
}

// stopped returns the error of a loop that ended with lastErr, joining ctxErr to
// it when that is not nil and lastErr does not already say it. Either may be nil:
// a loop can be stopped before its first attempt, or by an unretryable error with
// its context still live.
func stopped(ctxErr, lastErr error) error {
	switch {
	case lastErr == nil:
		return ctxErr
	case ctxErr == nil || errors.Is(lastErr, ctxErr):
		return lastErr
	default:
		return fmt.Errorf("%w: %w", ctxErr, lastErr)
	}
}

// wait sleeps out the backoff before the next attempt, reporting a context that
// went away underneath it.
//
// A hint on lastErr is a floor under the jittered backoff. MaxDelay caps it,
// because the hint is usually another process's number and the ceiling is this
// one's.
func (e *ExponentialBackoffPolicy) wait(ctx context.Context, op observability.Operation, attempt uint, lastErr error) error {
	// attempt is 0-indexed here and DelayFor is 1-indexed: the wait after
	// the first failed attempt is the first retry's delay.
	sleepDuration := e.jitter(DelayFor(e.config, attempt+1))

	if hint, ok := retry.HintedDelay(lastErr); ok {
		sleepDuration = max(sleepDuration, min(hint, e.config.MaxDelay.Duration()))
	}

	op.SpanOnly(delayKey, sleepDuration.String())

	return e.clock.Sleep(ctx, sleepDuration)
}

// exhausted reports a loop that spent every attempt it had.
//
// A loop with no error to report never ran — MaxAttempts is at least 1 after
// WithDefaults, so this is unreachable — and nil is the honest answer either
// way.
func (e *ExponentialBackoffPolicy) exhausted(ctx context.Context, op observability.Operation, attempts uint, lastErr error) error {
	op.SpanOnly(attemptsKey, attempts)

	if lastErr == nil {
		return nil
	}

	op.SpanOnly(exhaustedKey, true)
	e.exhaustionCounter.Add(ctx, 1, e.addOptions...)

	return op.Error(retry.Exhausted(attempts, lastErr), "retrying operation")
}
