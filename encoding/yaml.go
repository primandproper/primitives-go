package encoding

import (
	"regexp"
	"slices"
	"strings"

	"github.com/primandproper/primitives-go/v3/errors"

	"gopkg.in/yaml.v3"
)

const (
	yamlStringTag    = "!!str"
	yamlTimestampTag = "!!timestamp"
	yamlMergeKey     = "<<"
)

// maybeMisreadYAML matches every document in which yaml.v3 may have written one
// of the strings marshalYAML corrects, and some in which it has not: one holding
// a "<<", or a block scalar whose content starts with whitespace. yaml.v3 gives
// such a scalar an indentation hint, always 4, unless the whitespace is a tab. A
// yaml.Node can make the scalar a folded one, or put a comment beside its header.
var maybeMisreadYAML = regexp.MustCompile(`<<|[|>]4|[|>][-+]?(?: *#[^\n]*)?\n *\t`)

type (
	// flowYAML makes yaml.v3 write everything in Flow.Value in flow style, in which
	// it double-quotes a multi-line string rather than writing a block scalar. The
	// value sits inside a flow mapping, rather than being tagged `flow` itself,
	// because a yaml.Node ignores that tag.
	flowYAML struct {
		Flow flowYAMLValue `yaml:"flow,flow"`
	}

	flowYAMLValue struct {
		Value any `yaml:"value"`
	}
)

// marshalYAML is yaml.Marshal, corrected for two kinds of string yaml.v3 writes
// as something that does not read back as the same string: a multi-line one that
// starts with whitespace, and a map key of "<<".
//
// Any other document is returned exactly as yaml.Marshal wrote it. One that needs
// correcting is written again from a tree of nodes, with those strings quoted; it
// may lose the flow style of a field tagged `flow`, and a comment held by a
// yaml.Node inside it may move or be dropped.
//
// A key of "<<" is quoted whether it is a map's or a struct field's, so neither
// can be used to write a merge key. A yaml.Node can.
//
// Two values are written as yaml.Marshal writes them, misread strings included. A
// *yaml.Node holding a whole document is one, since its styles are its author's.
// The other is a value holding a yaml.Node whose comments yaml.v3 cannot write in
// flow style, which is where the strings are recovered from.
func marshalYAML(v any) ([]byte, error) {
	out, err := yaml.Marshal(v)
	if err != nil || !maybeMisreadYAML.Match(out) {
		return out, err
	}

	if node, ok := v.(*yaml.Node); ok && node.Kind == yaml.DocumentNode {
		return out, nil
	}

	intended := intendedYAML(v)
	if intended == nil {
		return out, nil
	}

	// The document as written has the better comments and styles, so it is mended
	// where it can be, and replaced only where a misread string changed its shape.
	var written yaml.Node
	if err = yaml.Unmarshal(out, &written); err == nil {
		mended, ok := mendYAML(written.Content[0], intended)
		if ok && !mended {
			return out, nil
		}

		if ok {
			intended = written.Content[0]
		}
	}

	corrected, err := yaml.Marshal(intended)
	if err != nil {
		return nil, errors.Wrap(err, "marshaling corrected YAML")
	}

	// yaml.v3 can write a comment where it changes what the document says.
	var reread yaml.Node
	if err = yaml.Unmarshal(corrected, &reread); err == nil && sameYAML(reread.Content[0], intended) {
		return corrected, nil
	}

	dropYAMLComments(intended)

	return yaml.Marshal(intended)
}

// intendedYAML returns the tree of nodes yaml.Marshal should have written for v,
// or nil if v holds comments that keep it from being recovered.
func intendedYAML(v any) *yaml.Node {
	flow, err := yaml.Marshal(flowYAML{Flow: flowYAMLValue{Value: v}})
	if err != nil {
		return nil
	}

	var document yaml.Node
	if err = yaml.Unmarshal(flow, &document); err != nil {
		return nil
	}

	// Each of the two wrapping mappings holds its key and then its value.
	wrapper := document.Content[0].Content[1]
	if len(wrapper.Content) != 2 || damagedYAML(wrapper) {
		return nil
	}

	intended := wrapper.Content[1]
	restyleYAML(intended)

	return intended
}

// damagedYAML reports whether a tree parsed from flow style may not be the one
// that was written. Only comments damage one, in two ways.
//
// For a comment between a key and a collection, yaml.v3 writes a comma after the
// key's colon, which ends the entry there: the colon is read as part of a plain
// key, or the value as an empty one. In flow style yaml.v3 quotes a string that is
// empty or holds a colon, so a plain one is always that damage.
//
// After a comment, yaml.v3 may also write one line break too many in a multi-line
// string that a yaml.Node asks to have single-quoted.
func damagedYAML(tree *yaml.Node) bool {
	const quoted = yaml.SingleQuotedStyle | yaml.DoubleQuotedStyle

	commented := anyYAMLNode(tree, func(node *yaml.Node) bool {
		return node.HeadComment != "" || node.LineComment != "" || node.FootComment != ""
	})

	return anyYAMLNode(tree, func(node *yaml.Node) bool {
		switch {
		case node.Kind != yaml.ScalarNode:
			return false
		case node.Style&quoted == 0:
			return node.Value == "" || strings.Contains(node.Value, ":")
		default:
			return commented && node.Style&yaml.SingleQuotedStyle != 0 && strings.Contains(node.Value, "\n")
		}
	})
}

// anyYAMLNode reports whether match holds for a node or for any beneath it.
func anyYAMLNode(node *yaml.Node, match func(*yaml.Node) bool) bool {
	return match(node) || slices.ContainsFunc(node.Content, func(child *yaml.Node) bool {
		return anyYAMLNode(child, match)
	})
}

// mendYAML gives written the scalars of intended wherever they differ, and
// reports whether any did. If the trees do not have the same shape it reports
// that they could not be matched, and written is not to be used.
func mendYAML(written, intended *yaml.Node) (mended, ok bool) {
	if written.Kind != intended.Kind || written.Anchor != intended.Anchor || len(written.Content) != len(intended.Content) {
		return false, false
	}

	switch {
	case written.Kind != yaml.ScalarNode:
		if written.Value != intended.Value {
			return false, false
		}
	case written.Value != intended.Value,
		written.Value == yamlMergeKey && written.ShortTag() != intended.ShortTag():
		written.Value, written.Tag, written.Style = intended.Value, intended.Tag, intended.Style
		mended = true
	}

	for i := range written.Content {
		childMended, childOK := mendYAML(written.Content[i], intended.Content[i])
		if !childOK {
			return false, false
		}

		mended = mended || childMended
	}

	return mended, true
}

func dropYAMLComments(node *yaml.Node) {
	node.HeadComment, node.LineComment, node.FootComment = "", "", ""

	for _, child := range node.Content {
		dropYAMLComments(child)
	}
}

// restyleYAML takes a tree parsed from flow style back to the styles yaml.Marshal
// would have chosen, except for the strings it chooses wrongly for.
func restyleYAML(node *yaml.Node) {
	node.Style &^= yaml.FlowStyle

	switch {
	case node.Kind != yaml.ScalarNode:
	case node.Style&yaml.SingleQuotedStyle != 0:
		// Only a yaml.Node asks for a multi-line string in single quotes, and
		// without them it would be written as a block scalar.
		if strings.Contains(node.Value, "\n") {
			break
		}

		// Single quotes are what the emitter falls back to when a plain string
		// would be misread where it stands, and flow style has more such places.
		node.Style &^= yaml.SingleQuotedStyle

		// One of those is the colon in a time.Time. A string that looks like a time
		// is double-quoted.
		if plain := (&yaml.Node{Kind: yaml.ScalarNode, Value: node.Value}); plain.ShortTag() == yamlTimestampTag {
			node.Tag = yamlTimestampTag
		}
	case strings.Contains(node.Value, "\n") && !strings.ContainsAny(firstRune(node.Value), "\n\t \u2028\u2029"):
		node.Style = node.Style&^yaml.DoubleQuotedStyle | yaml.LiteralStyle
	}

	if node.Kind == yaml.MappingNode {
		for i := 0; i+1 < len(node.Content); i += 2 {
			key, value := node.Content[i], node.Content[i+1]

			// Only a yaml.Node's "<<" is taken for a merge key, which it writes with
			// its tag. An untagged one merging an alias is a merge key too: no other
			// Go value is written as an alias. A map's key, or a struct field's, is
			// a string, even where its value could be merged.
			if key.Kind == yaml.ScalarNode && key.Value == yamlMergeKey &&
				key.Style&yaml.TaggedStyle == 0 && value.Kind != yaml.AliasNode {
				key.Tag = yamlStringTag
				key.Style = yaml.DoubleQuotedStyle
			}
		}
	}

	for _, child := range node.Content {
		restyleYAML(child)
	}
}

// sameYAML reports whether two trees hold the same values, whatever their styles.
func sameYAML(a, b *yaml.Node) bool {
	return a.Kind == b.Kind &&
		a.ShortTag() == b.ShortTag() &&
		a.Value == b.Value &&
		slices.EqualFunc(a.Content, b.Content, sameYAML)
}

func firstRune(s string) string {
	for _, r := range s {
		return string(r)
	}

	return ""
}
