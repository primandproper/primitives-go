package retrycfg

import (
	"context"
	"errors"
	"math"
	"testing"
	"time"

	"github.com/primandproper/primitives-go/v3/config"
	"github.com/primandproper/primitives-go/v3/retry"

	"github.com/shoenig/test"
	"github.com/shoenig/test/must"
	"pgregory.net/rapid"
)

// propertyDelayGen draws any positive delay, reaching for the largest often,
// since that is where a schedule computed in float64 overflows a Duration.
func propertyDelayGen() *rapid.Generator[int64] {
	return rapid.OneOf(
		rapid.Int64Range(1, math.MaxInt64),
		rapid.Int64Range(math.MaxInt64-1024, math.MaxInt64),
		rapid.Int64Range(int64(time.Millisecond), int64(time.Minute)),
	)
}

// propertyConfigGen draws the schedule of any Config that validates.
func propertyConfigGen() *rapid.Generator[Config] {
	return rapid.Custom(func(t *rapid.T) Config {
		return Config{
			InitialDelay: config.Duration(propertyDelayGen().Draw(t, "initialDelay")),
			MaxDelay:     config.Duration(propertyDelayGen().Draw(t, "maxDelay")),
			Multiplier: rapid.OneOf(
				rapid.Float64Range(1, 10),
				rapid.Float64Range(1, math.MaxFloat64),
			).Draw(t, "multiplier"),
			Jitter: rapid.SampledFrom([]string{"", JitterEqual, JitterFull, JitterNone}).Draw(t, "jitter"),
		}
	})
}

// jitterFloor is the least that the strategy cfg names may make of d.
func jitterFloor(cfg *Config, d time.Duration) time.Duration {
	switch cfg.Jitter {
	case JitterNone:
		return d
	case JitterFull:
		return 0
	default:
		return d / 2
	}
}

// TestProperty_DelayFor_NeverExceedsMaxDelay also requires a positive delay,
// which is what an overflow would not be.
func TestProperty_DelayFor_NeverExceedsMaxDelay(T *testing.T) {
	T.Parallel()

	rapid.Check(T, func(t *rapid.T) {
		cfg := propertyConfigGen().Draw(t, "config")
		must.NoError(t, cfg.ValidateWithContext(t.Context()))

		delay := DelayFor(cfg, rapid.OneOf(rapid.UintRange(0, 3), rapid.Uint()).Draw(t, "attempt"))

		test.Positive(t, delay)
		test.LessEq(t, cfg.MaxDelay.Duration(), delay)
	})
}

// TestProperty_ScheduledDelayFor_StaysWithinItsBounds allows a wait above
// MaxDelay in the one case that is documented: the millisecond floor, under a
// MaxDelay shorter than it.
func TestProperty_ScheduledDelayFor_StaysWithinItsBounds(T *testing.T) {
	T.Parallel()

	rapid.Check(T, func(t *rapid.T) {
		cfg := propertyConfigGen().Draw(t, "config")
		attempt := rapid.Int().Draw(t, "attempt")

		scheduled := DelayFor(cfg, uint(max(attempt, 1)))
		delay := ScheduledDelayFor(cfg, attempt)

		test.GreaterEq(t, max(jitterFloor(&cfg, scheduled), minScheduledDelay), delay)
		test.LessEq(t, max(scheduled, minScheduledDelay), delay)
		test.LessEq(t, max(cfg.MaxDelay.Duration(), minScheduledDelay), delay)
	})
}

// TestProperty_ExponentialBackoffPolicy_WaitsWithinItsBounds checks every wait
// of an exhausted loop. A hint raises a wait's bounds and, as Execute documents,
// is itself held to MaxDelay.
func TestProperty_ExponentialBackoffPolicy_WaitsWithinItsBounds(T *testing.T) {
	T.Parallel()

	rapid.Check(T, func(t *rapid.T) {
		cfg := propertyConfigGen().Draw(t, "config")
		cfg.MaxAttempts = rapid.UintRange(1, 10).Draw(t, "maxAttempts")
		draws := rapid.OneOf(rapid.Float64Range(0, 1), rapid.Just(1.0))

		var waits, hints []time.Duration

		policy, err := NewExponentialBackoffPolicy(cfg,
			WithClock(recordingClock(func(d time.Duration) { waits = append(waits, d) })),
			WithRand(func() float64 { return draws.Draw(t, "draw") }),
		)
		must.NoError(t, err)

		err = policy.Execute(t.Context(), func(context.Context) error {
			// Zero is no hint at all.
			hint := time.Duration(rapid.OneOf(rapid.Just(int64(0)), propertyDelayGen()).Draw(t, "hint"))
			hints = append(hints, hint)

			return retry.After(errors.New("transient"), hint)
		})
		must.ErrorIs(t, err, retry.ErrExhausted)
		must.SliceLen(t, int(cfg.MaxAttempts)-1, waits)

		for i, wait := range waits {
			scheduled := DelayFor(cfg, uint(i)+1)
			hint := min(hints[i], cfg.MaxDelay.Duration())

			test.GreaterEq(t, max(jitterFloor(&cfg, scheduled), hint), wait)
			test.LessEq(t, max(scheduled, hint), wait)
			test.LessEq(t, cfg.MaxDelay.Duration(), wait)
		}
	})
}
