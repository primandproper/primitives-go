package encoding_test

import (
	"testing"
	"time"

	"github.com/primandproper/primitives-go/v3/encoding"

	"github.com/shoenig/test"
	"github.com/shoenig/test/must"
	"gopkg.in/yaml.v3"
)

func TestEncode_YAMLRoundTripsStringsYAMLv3Misreads(T *testing.T) {
	T.Parallel()

	for name, value := range map[string]string{
		"newline alone":                "\n",
		"leading newline":              "\na",
		"leading tab, multi-line":      "\ta\n",
		"leading space, multi-line":    " a\nb",
		"leading U+2028, multi-line":   "\u2028a\n",
		"leading U+2029, multi-line":   "\u2029a\n",
		"merge key":                    "<<",
		"looks like a block scalar":    "a |4",
		"multi-line, holding a header": "a: |4\n    b\n",
	} {
		T.Run(name, func(t *testing.T) {
			t.Parallel()

			t.Run("alone", func(t *testing.T) {
				t.Parallel()
				roundTripYAML(t, value)
			})

			t.Run("map value", func(t *testing.T) {
				t.Parallel()
				roundTripYAML(t, map[string]string{"s": value})
			})

			t.Run("map key", func(t *testing.T) {
				t.Parallel()
				roundTripYAML(t, map[string]string{value: "v"})
			})

			t.Run("key of a map of maps", func(t *testing.T) {
				t.Parallel()
				roundTripYAML(t, map[string]map[string]string{value: {"a": "b"}})
			})

			t.Run("nested sequences", func(t *testing.T) {
				t.Parallel()
				roundTripYAML(t, [][]map[string][]string{{{"s": {value, "a"}}}, {{"t": {value}}}})
			})
		})
	}
}

func roundTripYAML[T any](t *testing.T, want T) {
	t.Helper()

	encoded, err := encoding.Encode(want, encoding.ContentTypeYAML)
	must.NoError(t, err)

	var got T
	must.NoError(t, encoding.Decode(encoded, encoding.ContentTypeYAML, &got), must.Sprintf("decoding %q", encoded))
	test.Eq(t, want, got, test.Sprintf("decoding %q", encoded))
}

func TestEncode_YAMLOnlyRestylesWhatIsMisread(T *testing.T) {
	T.Parallel()

	T.Run("leaves a document that reads back as yaml.v3 wrote it", func(t *testing.T) {
		t.Parallel()

		type document struct {
			Text   string   `yaml:"text"`
			Shift  string   `yaml:"shift"`
			Header string   `yaml:"header"`
			Tags   []string `yaml:"tags,flow"`
		}

		in := document{Text: "a\nb\n", Shift: "1 << 2", Header: "a |4", Tags: []string{"x", "y"}}

		want, err := yaml.Marshal(in)
		must.NoError(t, err)

		got, err := encoding.Encode(in, encoding.ContentTypeYAML)
		must.NoError(t, err)
		test.EqOp(t, string(want), string(got))
	})

	T.Run("keeps the usual style of the other strings", func(t *testing.T) {
		t.Parallel()

		got, err := encoding.Encode(map[string]any{
			"bad":   "\n",
			"comma": "a, b",
			"empty": "",
			"list":  []string{"yes", "x"},
			"lines": "a\nb\n",
			"num":   "12",
		}, encoding.ContentTypeYAML)
		must.NoError(t, err)
		test.EqOp(t, `bad: "\n"
comma: a, b
empty: ""
lines: |
    a
    b
list:
    - "yes"
    - x
num: "12"
`, string(got))
	})
}

// TestEncode_YAMLKeepsMergeKeys checks that a real merge key, which only a
// yaml.Node can hold, is not quoted along with the strings.
func TestEncode_YAMLKeepsMergeKeys(T *testing.T) {
	T.Parallel()

	const source = `
# comment on base
base: &base {a: x} # beside base
inline:
    <<: {a: x}
    # comment on b
    b: y
aliased:
    <<: *base
    b: y
`

	want := map[string]string{"a": "x", "b": "y"}

	for name, wrap := range map[string]func(document *yaml.Node) any{
		"document": func(document *yaml.Node) any { return document },
		"mapping":  func(document *yaml.Node) any { return document.Content[0] },
		"beside a misread string": func(document *yaml.Node) any {
			mapping := document.Content[0]
			mapping.Content = append(mapping.Content,
				&yaml.Node{Kind: yaml.ScalarNode, Value: "bad"},
				&yaml.Node{Kind: yaml.MappingNode, Content: []*yaml.Node{
					{Kind: yaml.ScalarNode, Value: "s"},
					{Kind: yaml.ScalarNode, Value: "\n"},
				}},
			)

			return mapping
		},
		"untagged alias beside a misread string": func(document *yaml.Node) any {
			mapping := document.Content[0]
			mapping.Content[5].Content[0].Tag = ""
			mapping.Content = append(mapping.Content,
				&yaml.Node{Kind: yaml.ScalarNode, Value: "bad"},
				&yaml.Node{Kind: yaml.MappingNode, Content: []*yaml.Node{
					{Kind: yaml.ScalarNode, Value: "s"},
					{Kind: yaml.ScalarNode, Value: "\n"},
				}},
			)

			return mapping
		},
	} {
		T.Run(name, func(t *testing.T) {
			t.Parallel()

			var document yaml.Node
			must.NoError(t, yaml.Unmarshal([]byte(source), &document))

			encoded, err := encoding.Encode(wrap(&document), encoding.ContentTypeYAML)
			must.NoError(t, err)
			t.Logf("%s", encoded)

			var got map[string]map[string]string
			must.NoError(t, encoding.Decode(encoded, encoding.ContentTypeYAML, &got), must.Sprintf("decoding %q", encoded))
			test.Eq(t, want, got["inline"])
			test.Eq(t, want, got["aliased"])

			if bad, ok := got["bad"]; ok {
				test.EqOp(t, "\n", bad["s"])
			}
		})
	}
}

// TestEncode_YAMLKeepsCommentedNodes checks documents whose comments yaml.v3
// writes correctly in block style and wrongly in flow style.
func TestEncode_YAMLKeepsCommentedNodes(T *testing.T) {
	T.Parallel()

	for name, source := range map[string]string{
		"key of a sequence":        "steps: # shell\n    - cat <<EOF\n",
		"quoted key of a sequence": "\"a: b\": # shell\n    - cat <<EOF\n",
		"key of a tagged mapping":  "steps: !shell # shell\n    a: cat <<EOF\n",
		"key above a merge key":    "base: &b\n    a: x\nsvc: # comment\n    !!merge <<: *b\n",
	} {
		T.Run(name, func(t *testing.T) {
			t.Parallel()

			var document yaml.Node
			must.NoError(t, yaml.Unmarshal([]byte(source), &document))

			want, err := yaml.Marshal(document.Content[0])
			must.NoError(t, err)

			got, err := encoding.Encode(document.Content[0], encoding.ContentTypeYAML)
			must.NoError(t, err)
			test.EqOp(t, string(want), string(got))

			type holder struct {
				Node yaml.Node `yaml:"node"`
			}

			want, err = yaml.Marshal(holder{Node: *document.Content[0]})
			must.NoError(t, err)

			got, err = encoding.Encode(holder{Node: *document.Content[0]}, encoding.ContentTypeYAML)
			must.NoError(t, err)
			test.EqOp(t, string(want), string(got))
		})
	}
}

func TestEncode_YAMLRoundTripsFoldedNodes(T *testing.T) {
	T.Parallel()

	for _, value := range []string{"\ta\nb\n", " a\nb\n", "\na\n", "a\n\tb\n", "a\n b\n", "\u2028a\n", "\u2029a\n"} {
		T.Run(value, func(t *testing.T) {
			t.Parallel()

			for _, comment := range []string{"", "# beside"} {
				in := map[string]*yaml.Node{
					"s": {Kind: yaml.ScalarNode, Value: value, Style: yaml.FoldedStyle, LineComment: comment},
				}

				encoded, err := encoding.Encode(in, encoding.ContentTypeYAML)
				must.NoError(t, err)

				var got map[string]string
				must.NoError(t, encoding.Decode(encoded, encoding.ContentTypeYAML, &got), must.Sprintf("decoding %q", encoded))
				test.Eq(t, map[string]string{"s": value}, got)
			}
		})
	}
}

// TestEncode_YAMLKeepsTimes checks that a time is not turned into a string by
// something else in its document being quoted.
func TestEncode_YAMLKeepsTimes(T *testing.T) {
	T.Parallel()

	at := time.Date(2026, time.December, 27, 13, 31, 6, 0, time.UTC)

	for name, beside := range map[string]string{
		"harmless":                "1 << 2",
		"misread":                 "\n",
		"misread as another key":  "\ta\nb: c",
		"misread, indented value": " a: b\nc",
	} {
		T.Run(name, func(t *testing.T) {
			t.Parallel()

			roundTripYAML(t, map[string]any{"at": at, "looks like one": at.Format(time.RFC3339), "s": beside})
			roundTripYAML(t, []any{[]any{map[string]any{"at": at, "s": beside}}})
		})
	}
}

func TestEncode_YAMLQuotesFieldNamedLikeAMergeKey(T *testing.T) {
	T.Parallel()

	in := struct {
		Field map[string]string `yaml:"<<"`
	}{Field: map[string]string{"a": "b"}}

	encoded, err := encoding.Encode(in, encoding.ContentTypeYAML)
	must.NoError(T, err)
	test.EqOp(T, "\"<<\":\n    a: b\n", string(encoded))
}

// TestEncode_YAMLNodeRegressions pins the shrunk cases the properties found.
func TestEncode_YAMLNodeRegressions(T *testing.T) {
	T.Parallel()

	str := func(value string, style yaml.Style) *yaml.Node {
		return &yaml.Node{Kind: yaml.ScalarNode, Tag: "!!str", Value: value, Style: style}
	}

	T.Run("single-quoted beside a misread string", func(t *testing.T) {
		t.Parallel()

		encoded, err := encoding.Encode([]*yaml.Node{
			str(" a\nb", yaml.SingleQuotedStyle),
			str(" a\nb", yaml.LiteralStyle),
		}, encoding.ContentTypeYAML)
		must.NoError(t, err)

		var got []string
		must.NoError(t, encoding.Decode(encoded, encoding.ContentTypeYAML, &got), must.Sprintf("decoding %q", encoded))
		test.Eq(t, []string{" a\nb", " a\nb"}, got)
	})

	T.Run("nothing but a comment", func(t *testing.T) {
		t.Parallel()

		encoded, err := encoding.Encode(&yaml.Node{Kind: yaml.ScalarNode, Tag: "!!null", FootComment: "# <<"}, encoding.ContentTypeYAML)
		must.NoError(t, err)
		test.StrContains(t, string(encoded), "# <<")
	})

	T.Run("single-quoted after a foot comment", func(t *testing.T) {
		t.Parallel()

		for _, comment := range []yaml.Node{{FootComment: "# <<"}, {LineComment: "# <<"}, {HeadComment: "# <<"}} {
			first := str("x", 0)
			first.HeadComment, first.LineComment, first.FootComment = comment.HeadComment, comment.LineComment, comment.FootComment

			in := []any{map[string]*yaml.Node{"a": first}, str("a\nb", yaml.SingleQuotedStyle)}

			want, err := yaml.Marshal(in)
			must.NoError(t, err)

			got, err := encoding.Encode(in, encoding.ContentTypeYAML)
			must.NoError(t, err)
			test.EqOp(t, string(want), string(got))
		}
	})
}

// TestEncode_YAMLKeepsPlainAndQuotedNodesApart checks values that yaml.v3 writes
// alike in flow style, beside a string that leaves its block style unparseable.
func TestEncode_YAMLKeepsPlainAndQuotedNodesApart(T *testing.T) {
	T.Parallel()

	const extra = `extra:
    empty: ''
    "null":
    date: '2026-01-01'
    time: '2026-01-01T00:00:00Z'
    real: 2026-01-01T00:00:00Z
    flow: [a, b]
`

	type document struct {
		Script string    `yaml:"script"`
		Extra  yaml.Node `yaml:"extra"`
	}

	var in document
	must.NoError(T, yaml.Unmarshal([]byte(extra), &in))

	in.Script = "\techo\nexit: 1\n"

	encoded, err := encoding.Encode(in, encoding.ContentTypeYAML)
	must.NoError(T, err)
	test.EqOp(T, `script: "\techo\nexit: 1\n"`+"\n"+extra, string(encoded))
}

// TestEncode_YAMLKeysThatLookLikeHeaders checks keys holding what would be a block
// scalar's header, with a comment, were it not quoted.
func TestEncode_YAMLKeysThatLookLikeHeaders(T *testing.T) {
	T.Parallel()

	for _, key := range []string{"a | # b", "a > # b", "|- # b", "it's | # b", `say "x" | # b`, "\t| # b", "a|#b", "a |"} {
		T.Run(key, func(t *testing.T) {
			t.Parallel()

			roundTripYAML(t, map[string]string{key: "\ta\n"})
			roundTripYAML(t, map[string]string{key: "\n\ta"})
			roundTripYAML(t, []map[string]map[string]string{{key: {key: "\ta\n", "s": "\n"}}})

			in := &yaml.Node{Kind: yaml.MappingNode, Content: []*yaml.Node{
				{Kind: yaml.ScalarNode, Tag: "!t", Style: yaml.TaggedStyle, Anchor: "k", Value: key},
				{Kind: yaml.ScalarNode, Tag: "!t", Style: yaml.TaggedStyle, Anchor: "v", Value: "\ta\n", LineComment: "# x | # y"},
			}}

			encoded, err := encoding.Encode(in, encoding.ContentTypeYAML)
			must.NoError(t, err)
			test.StrContains(t, string(encoded), "# x | # y")

			var got map[string]string
			must.NoError(t, encoding.Decode(encoded, encoding.ContentTypeYAML, &got), must.Sprintf("decoding %q", encoded))
			test.Eq(t, map[string]string{key: "\ta\n"}, got)
		})
	}
}
