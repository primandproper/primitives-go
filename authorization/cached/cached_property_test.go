package cached

import (
	"slices"
	"strings"
	"testing"

	"github.com/shoenig/test"
	"github.com/shoenig/test/must"
	"pgregory.net/rapid"
)

func TestProperty_Resolver_KeyIgnoresRoleOrderAndRepetition(T *testing.T) {
	T.Parallel()

	r := newTestResolver(T, &countingResolver{})

	rapid.Check(T, func(t *rapid.T) {
		// A name holding a NUL has no key: key refuses it, which
		// TestResolver_Key covers.
		name := rapid.String().Filter(func(s string) bool { return !strings.ContainsRune(s, 0) })

		names := rapid.SliceOfN(name, 1, 6).Draw(t, "roles")
		repeated := rapid.SliceOfN(rapid.SampledFrom(names), 0, 4).Draw(t, "repeated")
		rearranged := rapid.Permutation(slices.Concat(names, repeated)).Draw(t, "rearranged")

		want, err := r.key(names)
		must.NoError(t, err)

		got, err := r.key(rearranged)
		must.NoError(t, err)

		test.EqOp(t, want, got)
	})
}
