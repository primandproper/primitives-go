package encoding

import (
	"bytes"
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

// maybeMisreadYAML matches every document in which yaml.v3 may have written one
// of the strings marshalYAML corrects, and some in which it has not: one holding
// a "<<", or a block scalar whose content starts with whitespace. yaml.v3 gives
// such a scalar an indentation hint, always 4, unless the whitespace is a tab. A
// yaml.Node can put a comment beside the header, or make the scalar a folded one,
// which is misread if any of its lines starts with whitespace.
var maybeMisreadYAML = regexp.MustCompile(`<<|\|4|\|[-+]?(?: *#[^\n]*)?\n *\t|>4|>[-+]?(?: *#[^\n]*)?\n`)

// unhintedYAML matches the header of a block scalar whose content starts with a
// tab, split where its indentation hint belongs. It also matches a line of text
// inside a block scalar that looks like one.
//
// It reads the header's line from the start, because a quoted key on it can hold
// something that looks like a header too, as can the header's own comment. A " #"
// that is not in quotes starts a comment. No part of the pattern matches the start
// of what another is for, so a quoted key is never read as an unquoted one.
var unhintedYAML = regexp.MustCompile(`(?m)` +
	`^((?:[-?:] | )*` + // indentation, and the indicators of any collections opened here
	`(?:[&!][^ \n]* )*` + // an anchor and tag, of the key or of a value without one
	`(?:(?:"(?:[^"\\\n]|\\.)*":|'(?:[^'\n]|'')*':` + // a quoted key
	`|[^-?: \n"'#&!]|[-?:][^ \n])` + // or the start of an unquoted one
	`(?: +[^ #\n]|[^ \n])*?)?` + // the rest of the key, and the value's anchor and tag
	` *[|>])` +
	`([-+]?(?: +#[^\n]*)?\n *\t)`)

// indentedLine matches a string with a line, after its first, that starts with
// whitespace.
var indentedLine = regexp.MustCompile(`\n[ \t]`)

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
// correcting is written again from a tree of nodes, with those strings quoted. A
// comment held by a yaml.Node inside it may move or be dropped.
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
	if intended == nil || readsBackAsYAML(out, intended) {
		return out, nil
	}

	corrected, err := yaml.Marshal(intended)
	if err != nil {
		return nil, errors.Wrap(err, "marshaling corrected YAML")
	}

	// yaml.v3 can write a comment where it changes what the document says.
	if !readsBackAsYAML(corrected, intended) {
		dropYAMLComments(intended)

		return yaml.Marshal(intended)
	}

	return corrected, nil
}

// intendedYAML returns the tree of nodes yaml.Marshal should have written for v,
// with the strings it misreads quoted, or nil if v holds comments that keep it
// from being recovered.
//
// It takes two renderings to recover, since neither says everything. Block style
// has the right tags, styles and comments, but not the text of every block scalar.
// Flow style has that text, but quotes much that was plain, so a null or a time
// cannot be told from a string there.
func intendedYAML(v any) *yaml.Node {
	block, flow := blockYAMLTree(v), flowYAMLTree(v)
	if block == nil || flow == nil || !takeYAMLText(block, flow) {
		return nil
	}

	quoteMisreadYAML(block)

	return block
}

// blockYAMLTree returns v as a tree in which only the text of a block scalar may
// be wrong, or nil if its comments keep it from being parsed.
//
// The hint yaml.v3 gives a block scalar is the encoder's indent, but it steps into
// a sequence by 2 whatever that is. So at an indent of 2 the hint is right, and the
// one missing from a scalar that starts with a tab is known.
func blockYAMLTree(v any) *yaml.Node {
	var buf bytes.Buffer

	encoder := yaml.NewEncoder(&buf)
	encoder.SetIndent(2)

	if encoder.Encode(v) != nil || encoder.Close() != nil {
		return nil
	}

	return parseYAML(unhintedYAML.ReplaceAll(buf.Bytes(), []byte("${1}2${2}")))
}

// flowYAMLTree returns v as a tree parsed from flow style, or nil if its comments
// keep it from being parsed. Comments may also have changed the tree's shape:
// yaml.v3 writes a stray comma for one between a key and a collection.
func flowYAMLTree(v any) *yaml.Node {
	flow, err := yaml.Marshal(flowYAML{Flow: flowYAMLValue{Value: v}})
	if err != nil {
		return nil
	}

	tree := parseYAML(flow)
	if tree == nil {
		return nil
	}

	// Each of the two wrapping mappings holds its key and then its value.
	return tree.Content[1].Content[1]
}

// parseYAML returns the value of a document, or nil if it does not parse or is
// empty but for comments.
func parseYAML(encoded []byte) *yaml.Node {
	var document yaml.Node
	if yaml.Unmarshal(encoded, &document) != nil || len(document.Content) == 0 {
		return nil
	}

	return document.Content[0]
}

// takeYAMLText gives the block scalars of block the text they have in flow, and
// reports whether the two trees otherwise agree. If not, block is not to be used.
func takeYAMLText(block, flow *yaml.Node) bool {
	if block.Style&(yaml.LiteralStyle|yaml.FoldedStyle) != 0 {
		block.Value = flow.Value
	}

	return block.Kind == flow.Kind &&
		block.Anchor == flow.Anchor &&
		block.Value == flow.Value &&
		slices.EqualFunc(block.Content, flow.Content, takeYAMLText)
}

func dropYAMLComments(node *yaml.Node) {
	node.HeadComment, node.LineComment, node.FootComment = "", "", ""

	for _, child := range node.Content {
		dropYAMLComments(child)
	}
}

// quoteMisreadYAML double-quotes the strings yaml.v3 would write wrongly.
func quoteMisreadYAML(node *yaml.Node) {
	const block = yaml.LiteralStyle | yaml.FoldedStyle

	if node.Style&block != 0 && strings.ContainsAny(firstRune(node.Value), "\n\t \u2028\u2029") ||
		node.Style&yaml.FoldedStyle != 0 && indentedLine.MatchString(node.Value) {
		node.Style = node.Style&^block | yaml.DoubleQuotedStyle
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
		quoteMisreadYAML(child)
	}
}

// readsBackAsYAML reports whether a document parses as the tree it was meant to be.
func readsBackAsYAML(document []byte, intended *yaml.Node) bool {
	written := parseYAML(document)

	return written != nil && sameYAML(written, intended)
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
