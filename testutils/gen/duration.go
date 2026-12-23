package gen

import (
	"math"
	"time"

	"github.com/primandproper/primitives-go/v3/config"

	"pgregory.net/rapid"
)

// Duration generates every config.Duration there is: zero, negative spans,
// sub-microsecond ones whose string has a fractional part, and the int64
// extremes, whose strings are the longest time.Duration writes.
//
// The round values and the extremes are drawn explicitly because a uniform
// int64 almost never lands on them, and they are where a duration codec goes
// wrong: zero is the one value written with no unit, and the minimum has no
// positive counterpart.
func Duration() *rapid.Generator[config.Duration] {
	return rapid.OneOf(
		rapid.Map(rapid.Int64(), func(ns int64) config.Duration { return config.Duration(ns) }),
		rapid.SampledFrom([]config.Duration{
			0,
			config.Duration(time.Nanosecond),
			config.Duration(-time.Nanosecond),
			config.Duration(time.Millisecond),
			config.Duration(time.Second),
			config.Duration(10 * time.Minute),
			config.Duration(90 * time.Minute),
			config.Duration(math.MaxInt64),
			config.Duration(math.MinInt64),
		}),
	)
}
