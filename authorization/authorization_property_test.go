package authorization

import (
	"encoding/json"
	"testing"

	"github.com/shoenig/test"
	"github.com/shoenig/test/must"
	"pgregory.net/rapid"
)

// permissionSets generates a set of any permissions, the nil set included.
//
// It stops at valid UTF-8, which is what rapid.String draws, because both
// encodings are JSON arrays of strings and JSON has no way to carry other bytes.
func permissionSets() *rapid.Generator[*PermissionSet] {
	return rapid.OneOf(
		rapid.Just[*PermissionSet](nil),
		rapid.Map(
			// Drawn half from a small vocabulary, so that two sets often overlap.
			rapid.SliceOf(rapid.OneOf(
				rapid.SampledFrom([]Permission{"", permRead, permWrite, permDelete}),
				rapid.Map(rapid.String(), func(s string) Permission { return Permission(s) }),
			)),
			func(perms []Permission) *PermissionSet { return NewPermissionSet(perms...) },
		),
	)
}

func TestProperty_PermissionSet_JSONRoundTrip(T *testing.T) {
	T.Parallel()

	rapid.Check(T, func(t *rapid.T) {
		original := permissionSets().Draw(t, "set")

		encoded, err := json.Marshal(original)
		must.NoError(t, err)

		var decoded PermissionSet
		must.NoError(t, json.Unmarshal(encoded, &decoded))

		test.Eq(t, original.Slice(), decoded.Slice())
	})
}

func TestProperty_PermissionSet_BinaryRoundTrip(T *testing.T) {
	T.Parallel()

	rapid.Check(T, func(t *rapid.T) {
		original := permissionSets().Draw(t, "set")

		encoded, err := original.MarshalBinary()
		must.NoError(t, err)

		var decoded PermissionSet
		must.NoError(t, decoded.UnmarshalBinary(encoded))

		test.Eq(t, original.Slice(), decoded.Slice())
	})
}

func TestProperty_PermissionSet_UnionLaws(T *testing.T) {
	T.Parallel()

	rapid.Check(T, func(t *rapid.T) {
		a := permissionSets().Draw(t, "a")
		b := permissionSets().Draw(t, "b")
		c := permissionSets().Draw(t, "c")

		beforeA, beforeB, beforeC := a.Slice(), b.Slice(), c.Slice()

		// Without this, a Union that returned nothing would satisfy every law.
		union := a.Union(b)
		test.True(t, union.HasAll(beforeA...))
		test.True(t, union.HasAll(beforeB...))

		for _, p := range union.Slice() {
			test.True(t, a.Has(p) || b.Has(p))
		}

		test.Eq(t, union.Slice(), b.Union(a).Slice(), test.Sprint("commutative"))
		test.Eq(t, union.Union(c).Slice(), a.Union(b.Union(c)).Slice(), test.Sprint("associative"))
		test.Eq(t, union.Union(c).Slice(), a.Union(b, c).Slice(), test.Sprint("variadic"))
		test.Eq(t, beforeA, a.Union(a).Slice(), test.Sprint("idempotent"))

		test.Eq(t, beforeA, a.Slice(), test.Sprint("a was modified"))
		test.Eq(t, beforeB, b.Slice(), test.Sprint("b was modified"))
		test.Eq(t, beforeC, c.Slice(), test.Sprint("c was modified"))
	})
}
