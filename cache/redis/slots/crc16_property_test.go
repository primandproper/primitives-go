package slots

import (
	"strings"
	"testing"

	"github.com/shoenig/test"
	"pgregory.net/rapid"
)

// slotForKeyReference follows keyHashSlot in the Redis Cluster specification
// step for step, scanning by index the way the C does.
func slotForKeyReference(key string) uint16 {
	start := 0
	for start < len(key) && key[start] != '{' {
		start++
	}

	// No opening brace: hash the whole key.
	if start == len(key) {
		return crc16Reference(key) % SlotCount
	}

	end := start + 1
	for end < len(key) && key[end] != '}' {
		end++
	}

	// No closing brace, or nothing between the two: hash the whole key.
	if end == len(key) || end == start+1 {
		return crc16Reference(key) % SlotCount
	}

	return crc16Reference(key[start+1:end]) % SlotCount
}

// propertyKeyGen joins pieces that are mostly braces, so that empty, unclosed,
// nested and repeated tags are all common. The rest are arbitrary bytes, since a
// Redis key is one.
func propertyKeyGen() *rapid.Generator[string] {
	return rapid.Custom(func(t *rapid.T) string {
		pieces := rapid.SliceOfN(rapid.OneOf(
			rapid.SampledFrom([]string{"{", "}", "{}", "}{", "{{", "}}"}),
			rapid.StringMatching(`[a-z0-9:]{1,4}`),
			rapid.Map(rapid.SliceOfN(rapid.Byte(), 0, 8), func(b []byte) string { return string(b) }),
		), 0, 8).Draw(t, "pieces")

		return strings.Join(pieces, "")
	})
}

func TestProperty_SlotForKey_MatchesReferenceImpl(T *testing.T) {
	T.Parallel()

	rapid.Check(T, func(t *rapid.T) {
		key := propertyKeyGen().Draw(t, "key")

		test.EqOp(t, slotForKeyReference(key), SlotForKey(key), test.Sprintf("key %q", key))
	})
}
