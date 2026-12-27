package bitmask_test

import (
	"encoding/json"
	"math/bits"
	"testing"

	"github.com/primandproper/primitives-go/v3/bitmask"

	"github.com/shoenig/test"
	"github.com/shoenig/test/must"
	"pgregory.net/rapid"
)

// flagSet is the model a Bitmask is checked against: the positions of the bits
// that are set.
type flagSet map[int]bool

// positions is the set of bits a value holds, read one at a time so the model
// shares no arithmetic with the operations it checks.
func positions[T bitmask.Unsigned](value T) flagSet {
	set := flagSet{}

	for i := range 64 {
		if uint64(value)&(1<<i) != 0 {
			set[i] = true
		}
	}

	return set
}

// where returns the positions, of the 64 there could be, that keep admits.
func where(keep func(position int) bool) flagSet {
	set := flagSet{}

	for i := range 64 {
		if keep(i) {
			set[i] = true
		}
	}

	return set
}

// forEachWidth runs a property at every width a Bitmask can have.
func forEachWidth(t *testing.T, u8, u16, u32, u64 func(*rapid.T)) {
	t.Helper()

	for name, property := range map[string]func(*rapid.T){"uint8": u8, "uint16": u16, "uint32": u32, "uint64": u64} {
		t.Run(name, func(t *testing.T) {
			t.Parallel()

			rapid.Check(t, property)
		})
	}
}

func TestProperty_Bitmask_MatchesFlagSet(T *testing.T) {
	T.Parallel()

	forEachWidth(T,
		matchesFlagSet(rapid.Uint8()),
		matchesFlagSet(rapid.Uint16()),
		matchesFlagSet(rapid.Uint32()),
		matchesFlagSet(rapid.Uint64()),
	)
}

// matchesFlagSet draws flags as any value, not only single bits: a flag naming
// several bits is a legitimate argument, and so is one repeated.
func matchesFlagSet[T bitmask.Unsigned](values *rapid.Generator[T]) func(*rapid.T) {
	return func(t *rapid.T) {
		mask := bitmask.FromValue(values.Draw(t, "mask"))
		other := bitmask.FromValue(values.Draw(t, "other"))
		flags := rapid.SliceOfN(values, 0, 4).Draw(t, "flags")

		held, theirs := positions(mask.Value()), positions(other.Value())

		named := make([]flagSet, len(flags))
		for i, flag := range flags {
			named[i] = positions(flag)
		}

		// timesNamed is how many of the flags name a position.
		timesNamed := func(position int) (count int) {
			for _, set := range named {
				if set[position] {
					count++
				}
			}

			return count
		}

		before := mask

		test.Eq(t, where(func(p int) bool { return held[p] || timesNamed(p) > 0 }), positions(mask.Set(flags...).Value()), test.Sprint("Set"))
		test.Eq(t, where(func(p int) bool { return held[p] && timesNamed(p) == 0 }), positions(mask.Clear(flags...).Value()), test.Sprint("Clear"))
		test.Eq(t, where(func(p int) bool { return held[p] != (timesNamed(p)%2 == 1) }), positions(mask.Toggle(flags...).Value()), test.Sprint("Toggle"))
		test.Eq(t, where(func(p int) bool { return held[p] || theirs[p] }), positions(mask.Union(other).Value()), test.Sprint("Union"))
		test.Eq(t, where(func(p int) bool { return held[p] && theirs[p] }), positions(mask.Intersect(other).Value()), test.Sprint("Intersect"))
		test.Eq(t, where(func(p int) bool { return held[p] && !theirs[p] }), positions(mask.Difference(other).Value()), test.Sprint("Difference"))

		test.EqOp(t, before, mask, test.Sprint("an operation changed its receiver"))
	}
}

func TestProperty_Bitmask_JSONRoundTrip(T *testing.T) {
	T.Parallel()

	forEachWidth(T,
		jsonRoundTrips(rapid.Uint8()),
		jsonRoundTrips(rapid.Uint16()),
		jsonRoundTrips(rapid.Uint32()),
		jsonRoundTrips(rapid.Uint64()),
	)
}

func jsonRoundTrips[T bitmask.Unsigned](values *rapid.Generator[T]) func(*rapid.T) {
	// The largest value is the one a decoder with too narrow a width refuses, and
	// the 64-bit ones past 2^53 are what a float in the middle would round.
	largest := ^T(0)
	masks := rapid.OneOf(values, rapid.SampledFrom([]T{0, 1, largest, largest - 1, 1 << (bits.OnesCount64(uint64(largest)) - 1)}))

	return func(t *rapid.T) {
		want := bitmask.FromValue(masks.Draw(t, "mask"))

		encoded, err := json.Marshal(want)
		must.NoError(t, err)

		// Decoding replaces what the destination held, rather than adding to it.
		got := bitmask.FromValue(masks.Draw(t, "previous"))
		must.NoError(t, json.Unmarshal(encoded, &got))
		test.EqOp(t, want, got)
	}
}
