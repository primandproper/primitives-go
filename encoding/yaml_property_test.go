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
// to be drawn first, and tags.
func yamlNodes(depth int, commented bool) *rapid.Generator[*yaml.Node] {
	comments := rapid.Just("")
	if commented {
		comments = rapid.SampledFrom([]string{"", "", "", "# c", "# c: d\n# e", "# <<"})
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
			for _, name := range rapid.SliceOfNDistinct(rapid.SampledFrom([]string{"a", "b", "c: d", "", "e f"}), 0, 3, rapid.ID).Draw(t, "names") {
				key := yamlNodes(0, commented).Draw(t, "key")
				key.Value, key.Tag, key.Style = name, "!!str", 0
				node.Content = append(node.Content, key, yamlNodes(depth-1, commented).Draw(t, "value"))
			}
		default:
			node.Tag = "!!str"
			node.Value = rapid.SampledFrom([]string{"<<", "cat <<EOF", "x", "", "a: b", "a # b", "1", "a\nb", "\n", "\ta\nb: c\n", " a\nb"}).Draw(t, "scalar")
			node.Style = rapid.SampledFrom([]yaml.Style{0, yaml.DoubleQuotedStyle, yaml.SingleQuotedStyle, yaml.LiteralStyle}).Draw(t, "style")
		}

		return node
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

func readsBackAs(encoded []byte, want *yaml.Node) bool {
	var got yaml.Node

	return yaml.Unmarshal(encoded, &got) == nil && len(got.Content) == 1 && sameYAMLValues(got.Content[0], want)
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
