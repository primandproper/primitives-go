package httpclient

import (
	"slices"
	"testing"

	"github.com/shoenig/test"
	"pgregory.net/rapid"
)

func TestProperty_CacheKeyDigest_DistinctPartsDistinctDigests(T *testing.T) {
	T.Parallel()

	rapid.Check(T, func(t *rapid.T) {
		// A tiny alphabet holding the digits and the colon the encoding itself
		// uses, so that lists which would collide if merely joined come up.
		parts := rapid.SliceOfN(rapid.StringOfN(rapid.RuneFrom([]rune("01:a")), 0, 4, -1), 0, 4)

		one, two := parts.Draw(t, "one"), parts.Draw(t, "two")

		test.EqOp(t, slices.Equal(one, two), digest(one...) == digest(two...))
	})
}
