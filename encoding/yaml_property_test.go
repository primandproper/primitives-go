package encoding_test

import (
	"slices"
	"testing"

	"github.com/primandproper/primitives-go/v3/encoding"

	"github.com/shoenig/test/must"
	"gopkg.in/yaml.v3"
	"pgregory.net/rapid"
)

// yamlNodes draws a tree of nodes, up to depth collections deep, with comments
// anywhere a caller could put one. It leaves out aliases, whose anchors would have
// to be drawn first, and explicit tags.
func yamlNodes(depth int, commented bool) *rapid.Generator[*yaml.Node] {
	comments := rapid.Just("")
	if commented {
		comments = rapid.SampledFrom([]string{"", "", "", "# c", "# c: d\n# e", "# <<", "# x | # y"})
	}

	return rapid.Custom(func(t *rapid.T) *yaml.Node {
		node := &yaml.Node{
			Kind:        yaml.ScalarNode,
			HeadComment: comments.Draw(t, "head"),
			LineComment: comments.Draw(t, "line"),
			FootComment: comments.Draw(t, "foot"),
		}

		if depth > 0 {
			node.Kind = rapid.SampledFrom([]yaml.Kind{yaml.ScalarNode, yaml.SequenceNode, yaml.MappingNode}).Draw(t, "kind")
		}

		switch node.Kind {
		case yaml.SequenceNode:
			node.Content = rapid.SliceOfN(yamlNodes(depth-1, commented), 0, 3).Draw(t, "items")
		case yaml.MappingNode:
			for _, name := range rapid.SliceOfNDistinct(rapid.SampledFrom([]string{"a", "b", "c: d", "", "e f", "a | # b", "it's > # b", "a|#b"}), 0, 3, rapid.ID).Draw(t, "names") {
				key := yamlNodes(0, commented).Draw(t, "key")
				key.Value, key.Tag, key.Style = name, "!!str", 0
				node.Content = append(node.Content, key, yamlNodes(depth-1, commented).Draw(t, "value"))
			}
		default:
			node.Tag = "!!str"
			node.Value = rapid.SampledFrom([]string{
				"<<", "cat <<EOF", "x", "", "a: b", "a # b", "1", "a\nb", "2026-01-01", "2026-01-01T00:00:00Z",
				"\n", "\ta\nb: c\n", " a\nb", "\n a\nb", "\u2028a\n", "\u2029a\nb", "\n\ta\n", "a |\n\tb\n", "\ta |\n\tb |2\n\tc",
			}).Draw(t, "scalar")
			node.Style = rapid.SampledFrom([]yaml.Style{0, yaml.DoubleQuotedStyle, yaml.SingleQuotedStyle, yaml.LiteralStyle, yaml.FoldedStyle}).Draw(t, "style")

			// Values yaml.v3 writes plain, and quotes in flow style if at all.
			if plain := rapid.SampledFrom([]yaml.Node{
				{}, {}, {},
				{Tag: "!!null"},
				{Tag: "!!null", Value: "~"},
				{Tag: "!!int", Value: "1"},
				{Tag: "!!timestamp", Value: "2026-01-01"},
				{Tag: "!!timestamp", Value: "2026-01-01T00:00:00Z"},
			}).Draw(t, "plain"); plain.Tag != "" {
				node.Tag, node.Value, node.Style = plain.Tag, plain.Value, 0
			}
		}

		return node
	})
}

// TestProperty_Encode_YAMLPunctuationRoundTrip draws strings made of little but
// what YAML gives a meaning to, which are the ones a misread string's correction
// could take for part of the document.
func TestProperty_Encode_YAMLPunctuationRoundTrip(T *testing.T) {
	T.Parallel()

	text := rapid.StringOfN(rapid.SampledFrom([]rune("|>#\"'\\ \t\n:-+?&!<2a")), 0, 8, -1)

	rapid.Check(T, func(rt *rapid.T) {
		want := map[string][]map[string]string{}
		for _, key := range rapid.SliceOfNDistinct(text, 1, 3, rapid.ID).Draw(rt, "keys") {
			want[key] = rapid.SliceOfN(rapid.MapOfN(text, text, 1, 3), 1, 2).Draw(rt, "value")
		}

		encoded, err := encoding.Encode(want, encoding.ContentTypeYAML)
		must.NoError(rt, err)

		var got map[string][]map[string]string
		must.NoError(rt, encoding.Decode(encoded, encoding.ContentTypeYAML, &got), must.Sprintf("encoded as:\n%s", encoded))
		must.Eq(rt, want, got, must.Sprintf("encoded as:\n%s", encoded))
	})
}

// sameYAMLValues reports whether two trees hold the same values, whatever their
// styles and comments. A plain "<<" is tagged as a merge key even where it is a
// value, and so a string; yamlNodes draws none as a key.
func sameYAMLValues(a, b *yaml.Node) bool {
	tag := func(node *yaml.Node) string {
		if node.Value == "<<" {
			return "!!str"
		}

		return node.ShortTag()
	}

	return a.Kind == b.Kind &&
		tag(a) == tag(b) &&
		a.Value == b.Value &&
		slices.EqualFunc(a.Content, b.Content, sameYAMLValues)
}

// readsBackAs reports whether a document parses as want. An empty one is a null.
func readsBackAs(encoded []byte, want *yaml.Node) bool {
	var got yaml.Node
	if yaml.Unmarshal(encoded, &got) != nil {
		return false
	}

	if len(got.Content) == 0 {
		return want.Kind == yaml.ScalarNode && want.ShortTag() == "!!null"
	}

	return sameYAMLValues(got.Content[0], want)
}

func TestProperty_Encode_YAMLNodeRoundTrip(T *testing.T) {
	T.Parallel()

	rapid.Check(T, func(rt *rapid.T) {
		want := yamlNodes(3, false).Draw(rt, "node")

		encoded, err := encoding.Encode(want, encoding.ContentTypeYAML)
		must.NoError(rt, err)
		must.True(rt, readsBackAs(encoded, want), must.Sprintf("encoded as:\n%s", encoded))
	})
}

// TestProperty_Encode_YAMLCommentedNodeNeverWorse checks a document yaml.v3 writes
// correctly is still correct. yaml.v3 writes some comments where they change what
// the document says, so not every commented tree round-trips.
func TestProperty_Encode_YAMLCommentedNodeNeverWorse(T *testing.T) {
	T.Parallel()

	rapid.Check(T, func(rt *rapid.T) {
		want := yamlNodes(3, true).Draw(rt, "node")

		plain, err := yaml.Marshal(want)
		must.NoError(rt, err)

		encoded, err := encoding.Encode(want, encoding.ContentTypeYAML)
		must.NoError(rt, err)

		if readsBackAs(plain, want) {
			must.True(rt, readsBackAs(encoded, want), must.Sprintf("yaml.v3 wrote:\n%s\nencoded as:\n%s", plain, encoded))
		}
	})
}
