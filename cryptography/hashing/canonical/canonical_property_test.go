package canonical_test

import (
	"encoding/json"
	"testing"

	"github.com/primandproper/primitives-go/v3/cryptography/hashing/canonical"

	"github.com/shoenig/test"
	"github.com/shoenig/test/must"
	"pgregory.net/rapid"
)

// text generates valid UTF-8, weighted toward what canonical escapes. Invalid
// UTF-8 is left out because JSON cannot hold it: encoding/json replaces each bad
// byte with U+FFFD, so two different strings share one encoding.
func text() *rapid.Generator[string] {
	return rapid.OneOf(
		rapid.String(),
		rapid.StringOf(rapid.SampledFrom([]rune("\"\\<>&\b\f\n\r\t\x00\x1f\x7f\u2028\u2029\ufffd/aé😀"))),
	)
}

// jsonValue generates any value encoding/json decodes into an any, nested up to
// depth levels, so that a decoded value can be compared with the original
// directly.
func jsonValue(depth int) *rapid.Generator[any] {
	options := []*rapid.Generator[any]{
		rapid.Just[any](nil),
		rapid.Map(rapid.Bool(), func(b bool) any { return b }),
		rapid.Map(rapid.Float64(), func(f float64) any { return f }),
		rapid.Map(text(), func(s string) any { return s }),
	}

	if depth > 0 {
		options = append(options,
			rapid.Map(rapid.SliceOfN(jsonValue(depth-1), 0, 4), func(s []any) any { return s }),
			rapid.Map(rapid.MapOfN(text(), jsonValue(depth-1), 0, 4), func(m map[string]any) any { return m }),
		)
	}

	return rapid.OneOf(options...)
}

// ordered and reordered are one set of fields declared in two orders, so each
// converts to neither but encodes to the same members.
type (
	ordered struct {
		Labels map[string]any `json:"labels"`
		Name   string         `json:"name"`
		Nested nested         `json:"nested"`
		Count  int64          `json:"count"`
	}

	nested struct {
		First  string  `json:"first"`
		Second float64 `json:"second"`
	}

	reordered struct {
		Labels map[string]any  `json:"labels"`
		Name   string          `json:"name"`
		Nested nestedReordered `json:"nested"`
		Count  int64           `json:"count"`
	}

	nestedReordered struct {
		First  string  `json:"first"`
		Second float64 `json:"second"`
	}
)

func TestProperty_Sum_IgnoresKeyOrder(T *testing.T) {
	T.Parallel()

	rapid.Check(T, func(t *rapid.T) {
		labels := rapid.MapOfN(text(), jsonValue(1), 0, 8).Draw(t, "labels")

		keys := make([]string, 0, len(labels))
		for key := range labels {
			keys = append(keys, key)
		}

		// The same entries inserted in the opposite order, into a map that has
		// also held and dropped one more.
		inserted := map[string]any{"dropped": true}
		delete(inserted, "dropped")

		for i := range keys {
			key := keys[len(keys)-1-i]
			inserted[key] = labels[key]
		}

		original := ordered{
			Labels: labels,
			Name:   text().Draw(t, "name"),
			Count:  rapid.Int64().Draw(t, "count"),
			Nested: nested{First: text().Draw(t, "first"), Second: rapid.Float64().Draw(t, "second")},
		}

		want, err := canonical.Sum(original)
		must.NoError(t, err)

		equals := map[string]any{
			"map insertion order": ordered{Labels: inserted, Name: original.Name, Count: original.Count, Nested: original.Nested},
			"struct field order": reordered{
				Labels: inserted,
				Name:   original.Name,
				Count:  original.Count,
				Nested: nestedReordered{First: original.Nested.First, Second: original.Nested.Second},
			},
			"map in place of a struct": map[string]any{
				"nested": map[string]any{"second": original.Nested.Second, "first": original.Nested.First},
				"name":   original.Name,
				"count":  original.Count,
				"labels": inserted,
			},
		}

		for difference, value := range equals {
			got, sumErr := canonical.Sum(value)
			must.NoError(t, sumErr)
			test.EqOp(t, want, got, test.Sprintf("the digest depends on: %s", difference))
		}
	})
}

func TestProperty_Marshal_DecodesToTheSameValue(T *testing.T) {
	T.Parallel()

	rapid.Check(T, func(t *rapid.T) {
		want := jsonValue(3).Draw(t, "value")

		encoded, err := canonical.Marshal(want)
		must.NoError(t, err)
		must.True(t, json.Valid(encoded), must.Sprintf("not valid JSON: %q", encoded))

		var got any
		must.NoError(t, json.Unmarshal(encoded, &got))
		test.Eq(t, want, got)
	})
}
