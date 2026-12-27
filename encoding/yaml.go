package encoding

import (
	"regexp"
	"slices"
	"strings"

	"github.com/primandproper/primitives-go/v3/errors"

	"gopkg.in/yaml.v3"
)

const (
	yamlStringTag = "!!str"
	yamlMergeKey  = "<<"
)

// maybeMisreadYAML matches every document yaml.v3 may have written wrongly, and
// some it has not: one holding a "<<", or a block scalar whose content starts
// with whitespace. yaml.v3 gives such a scalar an indentation hint, always 4,
// unless the whitespace is a tab.
var maybeMisreadYAML = regexp.MustCompile(`<<|\|4|\|[-+]?\n *\t`)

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
// correcting is written again from a tree of nodes, with those strings quoted;
// it loses the flow style of any field tagged `flow`, and a comment held by a
// yaml.Node inside it may move.
//
// A *yaml.Node holding a whole document is left alone, since its styles are its
// author's.
func marshalYAML(v any) ([]byte, error) {
	out, err := yaml.Marshal(v)
	if err != nil || !maybeMisreadYAML.Match(out) {
		return out, err
	}

	if node, ok := v.(*yaml.Node); ok && node.Kind == yaml.DocumentNode {
		return out, nil
	}

	flow, err := yaml.Marshal(flowYAML{Flow: flowYAMLValue{Value: v}})
	if err != nil {
		return nil, errors.Wrap(err, "marshaling YAML in flow style")
	}

	var document yaml.Node
	if err = yaml.Unmarshal(flow, &document); err != nil {
		return nil, errors.Wrap(err, "parsing YAML in flow style")
	}

	// Each of the two wrapping mappings holds its key and then its value.
	intended := document.Content[0].Content[1].Content[1]
	restyleYAML(intended)

	var written yaml.Node
	if err = yaml.Unmarshal(out, &written); err == nil && sameYAML(written.Content[0], intended) {
		return out, nil
	}

	return yaml.Marshal(intended)
}

// restyleYAML takes a tree parsed from flow style back to the styles yaml.Marshal
// would have chosen, except for the strings it chooses wrongly for.
func restyleYAML(node *yaml.Node) {
	node.Style &^= yaml.FlowStyle

	switch {
	case node.Kind != yaml.ScalarNode:
	case node.Style&yaml.SingleQuotedStyle != 0:
		// Single quotes are what the emitter falls back to when a plain string
		// would be misread where it stands, and flow style has more such places.
		node.Style &^= yaml.SingleQuotedStyle
	case strings.Contains(node.Value, "\n") && !strings.ContainsAny(firstRune(node.Value), "\n\t \u2028\u2029"):
		node.Style = node.Style&^yaml.DoubleQuotedStyle | yaml.LiteralStyle
	}

	if node.Kind == yaml.MappingNode {
		for i := 0; i+1 < len(node.Content); i += 2 {
			key, value := node.Content[i], node.Content[i+1]

			// A merge key can only come from a yaml.Node, which writes it with its
			// tag. An untagged one merging an alias is a merge key too: no other Go
			// value is written as an alias.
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
