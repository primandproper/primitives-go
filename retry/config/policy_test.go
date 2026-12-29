package retrycfg

import (
	"context"
	"errors"
	"fmt"
	"math"
	"testing"
	"time"

	clockmock "github.com/primandproper/primitives-go/v3/clock/mock"
	"github.com/primandproper/primitives-go/v3/config"
	"github.com/primandproper/primitives-go/v3/retry"

	"github.com/shoenig/test"
	"github.com/shoenig/test/must"
)

func TestExponentialBackoffPolicy_Execute(T *testing.T) {
	T.Parallel()

	T.Run("success on first attempt", func(t *testing.T) {
		t.Parallel()

		policy := newPolicy(t, Config{MaxAttempts: 3})
		ctx := context.Background()
		attempts := 0

		err := policy.Execute(ctx, func(ctx context.Context) error {
			attempts++
			return nil
		})

		must.NoError(t, err)
		test.EqOp(t, 1, attempts)
	})

	T.Run("success after retries", func(t *testing.T) {
		t.Parallel()

		policy := newPolicy(t, Config{
			MaxAttempts:  5,
			InitialDelay: 1,
			MaxDelay:     10,
			Jitter:       JitterNone,
		})
		ctx := context.Background()
		attempts := 0

		err := policy.Execute(ctx, func(ctx context.Context) error {
			attempts++
			if attempts < 3 {
				return errors.New("transient")
			}
			return nil
		})

		must.NoError(t, err)
		test.EqOp(t, 3, attempts)
	})

	T.Run("returns last error after max attempts", func(t *testing.T) {
		t.Parallel()

		policy := newPolicy(t, Config{
			MaxAttempts:  3,
			InitialDelay: 1,
			MaxDelay:     10,
			Jitter:       JitterNone,
		})
		ctx := context.Background()
		attempts := 0
		expectedErr := errors.New("final failure")

		err := policy.Execute(ctx, func(ctx context.Context) error {
			attempts++
			if attempts < 3 {
				return errors.New("transient")
			}
			return expectedErr
		})

		must.Error(t, err)
		test.ErrorIs(t, err, expectedErr)
		test.EqOp(t, 3, attempts)
	})

	T.Run("stops immediately when the loop's own context is canceled", func(t *testing.T) {
		t.Parallel()

		policy := newPolicy(t, Config{
			MaxAttempts:  5,
			InitialDelay: config.Duration(time.Millisecond),
			MaxDelay:     config.Duration(10 * time.Millisecond),
		})
		attempts := 0

		ctx, cancel := context.WithCancel(t.Context())

		err := policy.Execute(ctx, func(context.Context) error {
			attempts++
			cancel()

			return context.Canceled
		})

		test.ErrorIs(t, err, context.Canceled)
		// Retrying under a canceled context is pointless; it must not burn all 5.
		test.EqOp(t, 1, attempts)
	})

	// The regression: a per-attempt timeout is the classic transient failure, and
	// matching the returned error against context.DeadlineExceeded made the loop
	// give up on attempt one for exactly the case it exists to survive.
	T.Run("retries a per-attempt deadline while the loop's context is live", func(t *testing.T) {
		t.Parallel()

		policy := newPolicy(t, Config{
			MaxAttempts:  5,
			InitialDelay: config.Duration(time.Millisecond),
			MaxDelay:     config.Duration(10 * time.Millisecond),
		})
		attempts := 0

		err := policy.Execute(t.Context(), func(ctx context.Context) error {
			attempts++

			// What an operation that bounds itself with its own timeout returns.
			attemptCtx, cancel := context.WithTimeout(ctx, time.Nanosecond)
			defer cancel()
			<-attemptCtx.Done()

			if attempts < 3 {
				return attemptCtx.Err()
			}

			return nil
		})

		test.NoError(t, err)
		test.EqOp(t, 3, attempts)
	})

	T.Run("stops immediately on an Unretryable error", func(t *testing.T) {
		t.Parallel()

		policy := newPolicy(t, Config{
			MaxAttempts:  5,
			InitialDelay: config.Duration(time.Millisecond),
			MaxDelay:     config.Duration(10 * time.Millisecond),
		})
		attempts := 0
		underlying := errors.New("fatal")

		err := policy.Execute(context.Background(), func(ctx context.Context) error {
			attempts++
			return retry.Unretryable(underlying)
		})

		test.ErrorIs(t, err, retry.ErrUnretryable)
		test.ErrorIs(t, err, underlying)
		test.EqOp(t, 1, attempts)
	})

	// Regression: a sub-2ns InitialDelay makes int64(delay)/2 truncate to 0, and
	// rand.Int64N(0) panics. With jitter enabled this would crash on the first
	// backoff instead of retrying.
	T.Run("does not panic when jitter delay is too small to halve", func(t *testing.T) {
		t.Parallel()

		policy := newPolicy(t, Config{
			MaxAttempts:  3,
			InitialDelay: 1,
			MaxDelay:     10,
			Jitter:       JitterEqual,
		})
		ctx := context.Background()
		attempts := 0

		err := policy.Execute(ctx, func(ctx context.Context) error {
			attempts++
			return errors.New("transient")
		})

		must.Error(t, err)
		test.EqOp(t, 3, attempts)
	})

	T.Run("respects context cancellation", func(t *testing.T) {
		t.Parallel()

		policy := newPolicy(t, Config{
			MaxAttempts:  10,
			InitialDelay: config.Duration(time.Hour),
			Jitter:       JitterNone,
		})
		ctx, cancel := context.WithCancel(context.Background())
		cancel()

		err := policy.Execute(ctx, func(ctx context.Context) error {
			return errors.New("fail")
		})

		must.Error(t, err)
		test.ErrorIs(t, err, context.Canceled)
	})
}

func TestDelayFor(T *testing.T) {
	T.Parallel()

	// The schedule this returns is the one Execute sleeps through and the one
	// outbox's relay persists as a timestamp, so these numbers are a contract
	// between two packages rather than an internal detail of either.
	T.Run("grows by the multiplier from a 1-indexed attempt", func(t *testing.T) {
		t.Parallel()

		cfg := Config{InitialDelay: config.Duration(100 * time.Millisecond), Multiplier: 2, MaxDelay: config.Duration(time.Hour)}

		test.EqOp(t, 100*time.Millisecond, DelayFor(cfg, 1))
		test.EqOp(t, 200*time.Millisecond, DelayFor(cfg, 2))
		test.EqOp(t, 400*time.Millisecond, DelayFor(cfg, 3))
		test.EqOp(t, 800*time.Millisecond, DelayFor(cfg, 4))
	})

	T.Run("caps at MaxDelay rather than growing without bound", func(t *testing.T) {
		t.Parallel()

		cfg := Config{InitialDelay: config.Duration(time.Second), Multiplier: 10, MaxDelay: config.Duration(30 * time.Second)}

		test.EqOp(t, 10*time.Second, DelayFor(cfg, 2))
		test.EqOp(t, 30*time.Second, DelayFor(cfg, 3))
		// Far enough out that the unclamped value would overflow a Duration.
		test.EqOp(t, 30*time.Second, DelayFor(cfg, 500))
	})

	// Each of these MaxDelays rounds up as a float64, and the last overflows a
	// Duration when it does. Found by TestProperty_DelayFor_NeverExceedsMaxDelay.
	T.Run("caps at a MaxDelay that a float64 rounds up", func(t *testing.T) {
		t.Parallel()

		for _, maxDelay := range []config.Duration{1<<53 + 3, math.MaxInt64 - 1024, math.MaxInt64} {
			cfg := Config{InitialDelay: maxDelay, Multiplier: 1, MaxDelay: maxDelay}

			test.EqOp(t, maxDelay.Duration(), DelayFor(cfg, 1))
		}
	})

	// Attempt counts arrive from stored rows and from loop indices, so a zero
	// is a plausible input rather than a programming error. Treating it as the
	// first attempt beats returning zero, which would schedule an immediate
	// retry of something that just failed.
	T.Run("treats an attempt below one as the first attempt", func(t *testing.T) {
		t.Parallel()

		cfg := Config{InitialDelay: config.Duration(250 * time.Millisecond), Multiplier: 2, MaxDelay: config.Duration(time.Minute)}

		test.EqOp(t, DelayFor(cfg, 1), DelayFor(cfg, 0))
	})

	T.Run("applies the defaults to a zero config", func(t *testing.T) {
		t.Parallel()

		test.EqOp(t, defaultInitialDelay, DelayFor(Config{}, 1))
		test.EqOp(t, defaultMaxDelay, DelayFor(Config{}, 100))
	})

	T.Run("does not mutate the config it is given", func(t *testing.T) {
		t.Parallel()

		cfg := Config{InitialDelay: config.Duration(100 * time.Millisecond), Multiplier: 2, MaxDelay: config.Duration(time.Hour)}
		before := cfg

		DelayFor(cfg, 5)

		test.EqOp(t, before, cfg)
	})
}

func TestExponentialBackoffPolicy_ContextCancellation(T *testing.T) {
	T.Parallel()

	T.Run("a context canceled before the first attempt returns its error", func(t *testing.T) {
		t.Parallel()

		ctx, cancel := context.WithCancel(t.Context())
		cancel()

		policy := newPolicy(t, Config{MaxAttempts: 3, InitialDelay: config.Duration(time.Millisecond)})

		attempts := 0
		err := policy.Execute(ctx, func(context.Context) error {
			attempts++

			return nil
		})

		// No attempt was made, so there is no operation error to report and the
		// context's own error is what the caller gets.
		test.ErrorIs(t, err, context.Canceled)
		test.EqOp(t, 0, attempts)
	})

	T.Run("cancellation after a failure reports both", func(t *testing.T) {
		t.Parallel()

		ctx, cancel := context.WithCancel(t.Context())
		t.Cleanup(cancel)

		policy := newPolicy(t, Config{
			MaxAttempts:  5,
			InitialDelay: config.Duration(time.Hour), // long enough that cancellation wins the sleep
			MaxDelay:     config.Duration(time.Hour),
			Multiplier:   2,
		})

		sentinel := errors.New("attempt failed")
		attempts := 0
		err := policy.Execute(ctx, func(context.Context) error {
			attempts++
			cancel()

			return sentinel
		})

		// The operation's error says why the work was failing, and the context's
		// says the loop was told to stop rather than gave up.
		test.ErrorIs(t, err, sentinel)
		test.ErrorIs(t, err, context.Canceled)
		test.EqOp(t, 1, attempts)
	})

	T.Run("exhausting every attempt returns the last error", func(t *testing.T) {
		t.Parallel()

		policy := newPolicy(t, Config{
			MaxAttempts:  3,
			InitialDelay: config.Duration(time.Nanosecond),
			MaxDelay:     config.Duration(time.Nanosecond),
			Multiplier:   1,
		})

		attempts := 0
		err := policy.Execute(t.Context(), func(context.Context) error {
			attempts++

			return fmt.Errorf("failure %d", attempts)
		})

		must.Error(t, err)
		test.EqOp(t, 3, attempts)
		test.StrContains(t, err.Error(), "failure 3")
	})
}

// newPolicy builds an uninstrumented policy, which is what a caller that names
// no observability gets.
func newPolicy(t *testing.T, cfg Config, opts ...Option) *ExponentialBackoffPolicy {
	t.Helper()

	policy, err := NewExponentialBackoffPolicy(cfg, opts...)
	must.NoError(t, err)

	return policy
}

func TestScheduledDelayFor(T *testing.T) {
	T.Parallel()

	// This is the schedule three workers write into a next_attempt_at column,
	// so these numbers are a contract between outbox, webhooks and saga rather
	// than an internal detail of any of them.
	T.Run("is DelayFor when jitter is off", func(t *testing.T) {
		t.Parallel()

		cfg := Config{InitialDelay: config.Duration(time.Second), Multiplier: 2, MaxDelay: config.Duration(10 * time.Second), Jitter: JitterNone}

		test.EqOp(t, time.Second, ScheduledDelayFor(cfg, 1))
		test.EqOp(t, 2*time.Second, ScheduledDelayFor(cfg, 2))
		test.EqOp(t, 4*time.Second, ScheduledDelayFor(cfg, 3))
		test.EqOp(t, 10*time.Second, ScheduledDelayFor(cfg, 9))
	})

	// Full jitter draws from below the schedule, so the cap still holds and the
	// un-jittered delay is still the ceiling.
	T.Run("jitter stays within the un-jittered bound", func(t *testing.T) {
		t.Parallel()

		cfg := Config{InitialDelay: config.Duration(time.Second), Multiplier: 2, MaxDelay: config.Duration(10 * time.Second), Jitter: JitterFull}

		for range 500 {
			got := ScheduledDelayFor(cfg, 3)

			must.GreaterEq(t, time.Millisecond, got)
			must.LessEq(t, 4*time.Second, got)
		}

		for range 500 {
			must.LessEq(t, cfg.MaxDelay.Duration(), ScheduledDelayFor(cfg, 100))
		}
	})

	T.Run("equal jitter is the default", func(t *testing.T) {
		t.Parallel()

		cfg := Config{InitialDelay: config.Duration(time.Second), Multiplier: 2, MaxDelay: config.Duration(10 * time.Second)}

		for range 500 {
			got := ScheduledDelayFor(cfg, 3)

			must.GreaterEq(t, 2*time.Second, got)
			must.Less(t, 4*time.Second, got)
		}
	})

	// A jittered delay can land arbitrarily close to zero, and a row that
	// becomes claimable immediately spins against whatever failure put it
	// there rather than waiting the failure out.
	T.Run("floors a near-zero draw at a millisecond", func(t *testing.T) {
		t.Parallel()

		cfg := Config{InitialDelay: config.Duration(time.Microsecond), Multiplier: 1, MaxDelay: config.Duration(time.Second), Jitter: JitterFull}

		for range 500 {
			test.EqOp(t, time.Millisecond, ScheduledDelayFor(cfg, 1))
		}
	})

	// The floor holds without jitter too: a sub-millisecond InitialDelay is
	// legal in a struct literal even though validation would reject it.
	T.Run("floors an un-jittered delay below a millisecond", func(t *testing.T) {
		t.Parallel()

		cfg := Config{InitialDelay: config.Duration(time.Nanosecond), Multiplier: 1, MaxDelay: config.Duration(time.Second), Jitter: JitterNone}

		test.EqOp(t, time.Millisecond, ScheduledDelayFor(cfg, 1))
	})

	// Attempt counts arrive from stored rows, where a zero or a negative is a
	// plausible value rather than a programming error. Signed, so that a
	// negative reads as "the first attempt" instead of wrapping into an
	// enormous exponent and returning MaxDelay.
	T.Run("treats a non-positive attempt as the first", func(t *testing.T) {
		t.Parallel()

		cfg := Config{InitialDelay: config.Duration(250 * time.Millisecond), Multiplier: 2, MaxDelay: config.Duration(time.Minute), Jitter: JitterNone}

		test.EqOp(t, ScheduledDelayFor(cfg, 1), ScheduledDelayFor(cfg, 0))
		test.EqOp(t, ScheduledDelayFor(cfg, 1), ScheduledDelayFor(cfg, -5))
	})
}

func TestNewExponentialBackoffPolicy(T *testing.T) {
	T.Parallel()

	T.Run("zero config", func(t *testing.T) {
		t.Parallel()

		policy, err := NewExponentialBackoffPolicy(Config{})
		must.NoError(t, err)
		test.EqOp(t, Config{}.WithDefaults(), policy.config)
	})

	T.Run("negative delay is refused rather than clamped", func(t *testing.T) {
		t.Parallel()

		policy, err := NewExponentialBackoffPolicy(Config{InitialDelay: config.Duration(-time.Second)})
		must.Error(t, err)
		test.Nil(t, policy)
	})

	T.Run("shrinking multiplier is refused rather than clamped", func(t *testing.T) {
		t.Parallel()

		policy, err := NewExponentialBackoffPolicy(Config{Multiplier: 0.5})
		must.Error(t, err)
		test.Nil(t, policy)
	})
}

// recordingClock never sleeps, and hands each wait it was asked for to record.
func recordingClock(record func(time.Duration)) *clockmock.ClockMock {
	return &clockmock.ClockMock{
		SleepFunc: func(ctx context.Context, d time.Duration) error {
			record(d)

			return ctx.Err()
		},
	}
}

// waitsFor runs cfg's policy against an operation that always returns failure,
// and returns the waits between the attempts.
func waitsFor(t *testing.T, cfg Config, failure error, opts ...Option) []time.Duration {
	t.Helper()

	var waits []time.Duration

	c := recordingClock(func(d time.Duration) { waits = append(waits, d) })
	policy := newPolicy(t, cfg, append([]Option{WithClock(c)}, opts...)...)

	must.ErrorIs(t, policy.Execute(t.Context(), func(context.Context) error { return failure }), failure)

	return waits
}

func TestExponentialBackoffPolicy_Jitter(T *testing.T) {
	T.Parallel()

	failure := errors.New("transient")

	T.Run("the zero config spreads its waits within the equal-jitter bounds", func(t *testing.T) {
		t.Parallel()

		distinct := map[time.Duration]struct{}{}

		for range 1000 {
			waits := waitsFor(t, Config{}, failure)
			must.SliceLen(t, 2, waits)

			must.GreaterEq(t, 100*time.Millisecond, waits[1])
			must.Less(t, 200*time.Millisecond, waits[1])

			distinct[waits[1]] = struct{}{}
		}

		test.Greater(t, 1, len(distinct))
	})

	T.Run("none waits the exact schedule", func(t *testing.T) {
		t.Parallel()

		test.Eq(t,
			[]time.Duration{100 * time.Millisecond, 200 * time.Millisecond, 400 * time.Millisecond},
			waitsFor(t, Config{MaxAttempts: 4, Jitter: JitterNone}, failure))
	})

	T.Run("full reaches the bottom of the interval, which equal does not", func(t *testing.T) {
		t.Parallel()

		zero := WithRand(func() float64 { return 0 })

		test.Eq(t, []time.Duration{0}, waitsFor(t, Config{MaxAttempts: 2, Jitter: JitterFull}, failure, zero))
		test.Eq(t, []time.Duration{50 * time.Millisecond}, waitsFor(t, Config{MaxAttempts: 2, Jitter: JitterEqual}, failure, zero))
	})
}

func TestExponentialBackoffPolicy_DelayHint(T *testing.T) {
	T.Parallel()

	failure := errors.New("throttled")

	T.Run("the next wait is at least the hint", func(t *testing.T) {
		t.Parallel()

		waits := waitsFor(t, Config{MaxAttempts: 2}, retry.After(failure, 2*time.Second))
		test.Eq(t, []time.Duration{2 * time.Second}, waits)
	})

	T.Run("a hint above MaxDelay waits MaxDelay", func(t *testing.T) {
		t.Parallel()

		waits := waitsFor(t, Config{MaxAttempts: 2}, retry.After(failure, time.Hour))
		test.Eq(t, []time.Duration{defaultMaxDelay}, waits)
	})

	T.Run("a hint below the backoff does not shorten it", func(t *testing.T) {
		t.Parallel()

		waits := waitsFor(t, Config{MaxAttempts: 2, Jitter: JitterNone}, retry.After(failure, time.Millisecond))
		test.Eq(t, []time.Duration{defaultInitialDelay}, waits)
	})
}

func TestWithRetryIf(T *testing.T) {
	T.Parallel()

	transient := errors.New("transient")
	invalid := errors.New("invalid")

	run := func(t *testing.T, failure error, opts ...Option) (attempts int, err error) {
		t.Helper()

		policy := newPolicy(t, Config{}, append([]Option{WithClock(recordingClock(func(time.Duration) {}))}, opts...)...)
		err = policy.Execute(t.Context(), func(context.Context) error {
			attempts++

			return failure
		})

		return attempts, err
	}

	onlyTransient := WithRetryIf(func(err error) bool { return errors.Is(err, transient) })

	T.Run("a rejected error runs the operation once", func(t *testing.T) {
		t.Parallel()

		attempts, err := run(t, invalid, onlyTransient)
		test.EqOp(t, 1, attempts)
		test.ErrorIs(t, err, invalid)
		// Refused rather than exhausted: the loop had attempts left.
		test.False(t, errors.Is(err, retry.ErrExhausted))
	})

	T.Run("an accepted error is retried", func(t *testing.T) {
		t.Parallel()

		attempts, err := run(t, transient, onlyTransient)
		test.EqOp(t, defaultMaxAttempts, attempts)
		test.ErrorIs(t, err, retry.ErrExhausted)
	})

	T.Run("Unretryable wins over a predicate that accepts everything", func(t *testing.T) {
		t.Parallel()

		attempts, err := run(t, retry.Unretryable(transient), WithRetryIf(func(error) bool { return true }))
		test.EqOp(t, 1, attempts)
		test.ErrorIs(t, err, transient)
	})

	T.Run("nil is ignored", func(t *testing.T) {
		t.Parallel()

		attempts, err := run(t, invalid, WithRetryIf(nil))
		test.EqOp(t, defaultMaxAttempts, attempts)
		test.Error(t, err)
	})
}

func TestExponentialBackoffPolicy_CancelledDuringBackoff(t *testing.T) {
	t.Parallel()

	ctx, cancel := context.WithCancel(t.Context())
	t.Cleanup(cancel)

	lastOpErr := errors.New("connection refused")
	attempts := 0

	policy := newPolicy(t, Config{}, WithClock(recordingClock(func(time.Duration) { cancel() })))
	err := policy.Execute(ctx, func(context.Context) error {
		attempts++

		return lastOpErr
	})

	test.ErrorIs(t, err, context.Canceled)
	test.ErrorIs(t, err, lastOpErr)
	test.EqOp(t, 1, attempts)
}
