package encoding_test

import (
	"math"
	"strings"
	"testing"
	"time"

	"github.com/primandproper/primitives-go/v3/encoding"

	"github.com/shoenig/test"
	"github.com/shoenig/test/must"
	"pgregory.net/rapid"
)

// record is what every content type can hold. Its slices and pointers are left
// out when empty, so that absent is written one way everywhere: XML and TOML
// have no null, and YAML writes a nil slice as an empty one. The xml tags do
// without omitempty, which in a slice drops the empty elements, and which a nil
// slice or pointer does not need.
type record struct {
	At       time.Time   `json:"at"                 toml:"at"                 xml:"at"       yaml:"at"`
	Optional *int64      `json:"optional,omitempty" toml:"optional,omitempty" xml:"optional" yaml:"optional,omitempty"`
	Child    *recordItem `json:"child,omitempty"    toml:"child,omitempty"    xml:"child"    yaml:"child,omitempty"`
	Name     string      `json:"name"               toml:"name"               xml:"name"     yaml:"name"`
	// Attribute is an attribute in XML, which escapes one differently.
	Attribute string       `json:"attribute"       toml:"attribute"       xml:"attribute,attr" yaml:"attribute"`
	Tags      []string     `json:"tags,omitempty"  toml:"tags,omitempty"  xml:"tags"           yaml:"tags,omitempty"`
	Items     []recordItem `json:"items,omitempty" toml:"items,omitempty" xml:"items"          yaml:"items,omitempty"`
	Signed    int64        `json:"signed"          toml:"signed"          xml:"signed"         yaml:"signed"`
	Unsigned  uint64       `json:"unsigned"        toml:"unsigned"        xml:"unsigned"       yaml:"unsigned"`
	Ratio     float64      `json:"ratio"           toml:"ratio"           xml:"ratio"          yaml:"ratio"`
	Enabled   bool         `json:"enabled"         toml:"enabled"         xml:"enabled"        yaml:"enabled"`
}

type recordItem struct {
	Label string `json:"label" toml:"label" xml:"label" yaml:"label"`
	Count int32  `json:"count" toml:"count" xml:"count" yaml:"count"`
}

// attributes is a record with the map encoding/xml has no encoding for.
type attributes struct {
	Values map[string]string `json:"values,omitempty" toml:"values,omitempty" yaml:"values,omitempty"`
}

// inXML reports whether XML 1.0 has a way to write r. encoding/xml replaces any
// other character with U+FFFD, even as a character reference.
func inXML(r rune) bool {
	return r == '\t' || r == '\n' || r == '\r' ||
		r >= 0x20 && r <= 0xD7FF ||
		r >= 0xE000 && r <= 0xFFFD ||
		r >= 0x10000 && r <= 0x10FFFF
}

// text generates the strings ct can hold, weighted toward the ones some format
// quotes, escapes or reads as another type. Invalid UTF-8 is left out for all of
// them, because all but YAML are defined over Unicode text and either replace
// the bad bytes or refuse them.
func text(ct encoding.ContentType) *rapid.Generator[string] {
	runes := rapid.OneOf(
		rapid.Rune(),
		rapid.SampledFrom([]rune("a1 \n\r\t\"'\\<>&:#-?|{}[],~=%@`\x00\x1f\x7f\u0085\u2028\ufeff\ufffeé😀")),
	)

	if ct == encoding.ContentTypeXML {
		runes = runes.Filter(inXML)
	}

	return rapid.OneOf(
		rapid.StringOfN(runes, 0, 12, -1),
		rapid.SampledFrom([]string{"", "null", "~", "true", "no", "0x1f", "1e3", "2001-01-01", "---", "...", "<<", "]]>"}),
	)
}

func records(ct encoding.ContentType) *rapid.Generator[record] {
	// A TOML integer is a signed 64-bit one, so the upper half of a uint64 has no
	// TOML form.
	largest := uint64(math.MaxUint64)
	if ct == encoding.ContentTypeTOML {
		largest = math.MaxInt64
	}

	items := rapid.Custom(func(t *rapid.T) recordItem {
		return recordItem{Label: text(ct).Draw(t, "label"), Count: rapid.Int32().Draw(t, "count")}
	})

	return rapid.Custom(func(t *rapid.T) record {
		r := record{
			Name:      text(ct).Draw(t, "name"),
			Attribute: text(ct).Draw(t, "attribute"),
			Optional:  rapid.Ptr(rapid.Int64(), true).Draw(t, "optional"),
			Child:     rapid.Ptr(items, true).Draw(t, "child"),
			Signed:    rapid.Int64().Draw(t, "signed"),
			Unsigned:  rapid.Uint64Max(largest).Draw(t, "unsigned"),
			// NaN and the infinities are left out: JSON has none of them.
			Ratio:   rapid.Float64().Draw(t, "ratio"),
			Enabled: rapid.Bool().Draw(t, "enabled"),
			// Years 1 to 9999, which is as far as RFC 3339 goes.
			At: time.Unix(
				rapid.Int64Range(-62135596800, 253402300799).Draw(t, "seconds"),
				rapid.Int64Range(0, 999_999_999).Draw(t, "nanoseconds"),
			).UTC(),
		}

		if tags := rapid.SliceOfN(text(ct), 0, 3).Draw(t, "tags"); len(tags) > 0 {
			r.Tags = tags
		}

		if drawn := rapid.SliceOfN(items, 0, 3).Draw(t, "items"); len(drawn) > 0 {
			r.Items = drawn
		}

		return r
	})
}

// misreadByYAML reports whether yaml.v3 may write s as something that does not
// read back as s: a multi-line string that starts with whitespace. See #289.
func misreadByYAML(s string) bool {
	return strings.Contains(s, "\n") && strings.ContainsAny(string([]rune(s)[:1]), "\n\t \u2028\u2029")
}

// skipMisreadByYAML skips a case that is only expected to fail because of #289.
func skipMisreadByYAML(t *rapid.T, ct encoding.ContentType, values ...string) {
	if ct != encoding.ContentTypeYAML {
		return
	}

	for _, value := range values {
		if misreadByYAML(value) {
			t.Skip("blocked by #289")
		}
	}
}

func TestProperty_Encode_DecodeRoundTrip(T *testing.T) {
	T.Parallel()

	for _, ct := range encoding.ContentTypes {
		T.Run(ct.String(), func(t *testing.T) {
			t.Parallel()

			rapid.Check(t, func(rt *rapid.T) {
				want := records(ct).Draw(rt, "record")

				held := append([]string{want.Name, want.Attribute}, want.Tags...)
				if want.Child != nil {
					held = append(held, want.Child.Label)
				}

				for _, item := range want.Items {
					held = append(held, item.Label)
				}

				skipMisreadByYAML(rt, ct, held...)

				encoded, err := encoding.Encode(want, ct)
				must.NoError(rt, err)

				var got record
				must.NoError(rt, encoding.Decode(encoded, ct, &got))
				test.Eq(rt, want, got)
			})
		})
	}
}

// TestProperty_Encode_MapRoundTrip is the maps the property above leaves out.
// XML is not here because encoding/xml has no encoding for one.
func TestProperty_Encode_MapRoundTrip(T *testing.T) {
	T.Parallel()

	for _, ct := range encoding.ContentTypes {
		if ct == encoding.ContentTypeXML {
			continue
		}

		T.Run(ct.String(), func(t *testing.T) {
			t.Parallel()

			rapid.Check(t, func(rt *rapid.T) {
				var want attributes
				if values := rapid.MapOfN(text(ct), text(ct), 0, 4).Draw(rt, "values"); len(values) > 0 {
					want.Values = values
				}

				for key, value := range want.Values {
					skipMisreadByYAML(rt, ct, key, value)

					if ct == encoding.ContentTypeYAML && key == "<<" {
						rt.Skip("blocked by #289")
					}
				}

				encoded, err := encoding.Encode(want, ct)
				must.NoError(rt, err)

				var got attributes
				must.NoError(rt, encoding.Decode(encoded, ct, &got))
				test.Eq(rt, want, got)
			})
		})
	}
}

// TestEncode_YAMLStringsThatDoNotRoundTrip pins the shrunk cases the properties
// above skip.
func TestEncode_YAMLStringsThatDoNotRoundTrip(T *testing.T) {
	T.Parallel()

	for name, want := range map[string]map[string]string{
		"newline alone":           {"s": "\n"},
		"leading tab, multi-line": {"s": "\ta\n"},
		"merge key":               {"<<": "v"},
	} {
		T.Run(name, func(t *testing.T) {
			t.Parallel()

			t.Skip("blocked by #289")

			encoded, err := encoding.Encode(want, encoding.ContentTypeYAML)
			must.NoError(t, err)

			var got map[string]string
			must.NoError(t, encoding.Decode(encoded, encoding.ContentTypeYAML, &got))
			test.Eq(t, want, got)
		})
	}
}

// TestProperty_Decode_ArbitraryBytesNeverPanic draws noise, and also a valid
// document with some bytes overwritten and the end cut off, which gets further
// into a parser than noise does. Whether either is an error is the format's to
// say; a panic fails the property by itself.
func TestProperty_Decode_ArbitraryBytesNeverPanic(T *testing.T) {
	T.Parallel()

	for _, ct := range encoding.ContentTypes {
		T.Run(ct.String(), func(t *testing.T) {
			t.Parallel()

			rapid.Check(t, func(rt *rapid.T) {
				input := rapid.SliceOfN(rapid.Byte(), 0, 256).Draw(rt, "noise")

				if rapid.Bool().Draw(rt, "damaged") {
					encoded, err := encoding.Encode(records(ct).Draw(rt, "record"), ct)
					must.NoError(rt, err)

					for _, b := range input[:min(len(input), 8)] {
						encoded[rapid.IntRange(0, len(encoded)-1).Draw(rt, "position")] = b
					}

					input = encoded[:rapid.IntRange(0, len(encoded)).Draw(rt, "length")]
				}

				var (
					typed   record
					mapped  map[string]any
					untyped any
				)

				for _, dest := range []any{&typed, &mapped, &untyped} {
					if err := encoding.Decode(input, ct, dest); err != nil {
						rt.Logf("decoding into %T: %v", dest, err)
					}
				}
			})
		})
	}
}
