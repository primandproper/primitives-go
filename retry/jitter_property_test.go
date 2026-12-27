package retry

import (
	"math"
	"testing"
	"time"

	"github.com/shoenig/test"
	"github.com/shoenig/test/must"
	"pgregory.net/rapid"
)

// propertyDelayGen draws any positive delay, reaching for the largest often. A
// Duration there has more digits than the float64 a draw is multiplied in.
func propertyDelayGen() *rapid.Generator[int64] {
	return rapid.OneOf(
		rapid.Int64Range(1, math.MaxInt64),
		rapid.Int64Range(math.MaxInt64-1024, math.MaxInt64),
	)
}

// propertyDrawGen draws what a Rand may return. One is outside Rand's own
// interval, but retry/config's WithRand accepts it, to mean the whole delay.
func propertyDrawGen() *rapid.Generator[float64] {
	return rapid.OneOf(
		rapid.Float64Range(0, 1),
		rapid.SampledFrom([]float64{0, math.Nextafter(1, 0), 1}),
	)
}

// TestProperty_Jitter_StaysWithinItsBounds holds each strategy to the interval
// its documentation names, whatever the draw.
func TestProperty_Jitter_StaysWithinItsBounds(T *testing.T) {
	T.Parallel()

	rapid.Check(T, func(t *rapid.T) {
		d := time.Duration(propertyDelayGen().Draw(t, "delay"))
		draw := propertyDrawGen().Draw(t, "draw")
		source := func() float64 { return draw }

		full := Full(source)(d)
		must.GreaterEq(t, 0, full)
		must.LessEq(t, d, full)

		equal := Equal(source)(d)
		must.GreaterEq(t, d/2, equal)
		must.LessEq(t, d, equal)

		// The upper end is open for a draw below one, except that Equal
		// returns a delay too small to halve as it is.
		if draw < 1 {
			test.Less(t, d, full)

			if d > 1 {
				test.Less(t, d, equal)
			}
		}

		test.EqOp(t, d, None(d))

		floor := time.Duration(propertyDelayGen().Draw(t, "floor"))
		test.EqOp(t, max(full, floor), Full(source).AtLeast(floor)(d))
	})
}
