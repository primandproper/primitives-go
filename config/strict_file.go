package config

import (
	"bytes"
	"context"
	"encoding/json"
	"io"
	"reflect"
	"slices"
	"strconv"
	"strings"

	"github.com/primandproper/primitives-go/v3/encoding"
	"github.com/primandproper/primitives-go/v3/errors"

	"github.com/BurntSushi/toml"
	"go.yaml.in/yaml/v4"
)

// The decoders' own strict modes do not say enough to use: encoding/json stops at
// the first unknown key and leaves out its path, the YAML decoder gives a line and
// no path, and the TOML decoder counts the contents of an any as unknown. So the
// file is walked next to the config's type instead, matching keys to fields as each
// decoder does.

// fileValue is a value in a config file, in any format. A value that is neither an
// object nor a list has no members and no items.
type fileValue interface {
	members() []*fileMember
	items() []fileValue
}

type fileMember struct {
	value fileValue
	key   string
}

// fileFormat is what the walk has to know about one format.
type fileFormat struct {
	// raw is a struct type the decoder fills with the undecoded value, or nil.
	raw reflect.Type
	// field finds the field of a struct type that a key is read into. The type is
	// nil when the key is read but there is no one field to follow it to.
	field func(t reflect.Type, key string) (reflect.Type, bool)
	// selfDecoders are the interfaces through which a type takes over its own
	// decoding.
	selfDecoders []reflect.Type
}

var (
	jsonFormat = fileFormat{
		field:        jsonField,
		selfDecoders: []reflect.Type{reflect.TypeFor[json.Unmarshaler]()},
	}
	tomlFormat = fileFormat{
		field:        tomlField,
		selfDecoders: []reflect.Type{reflect.TypeFor[toml.Unmarshaler]()},
		raw:          reflect.TypeFor[toml.Primitive](),
	}
	yamlFormat = fileFormat{
		field: yamlField,
		selfDecoders: []reflect.Type{
			reflect.TypeFor[yaml.Unmarshaler](),
			reflect.TypeFor[interface {
				UnmarshalYAML(unmarshal func(any) error) error
			}](),
		},
		raw: reflect.TypeFor[yaml.Node](),
	}
)

// unknownKeys returns the path of every key in contents that decoding into a t
// ignores. A key inside one of those is not listed as well. contents must be known
// to decode into a t.
func unknownKeys(ctx context.Context, contents []byte, ct encoding.ContentType, t reflect.Type) ([]string, error) {
	var (
		format *fileFormat
		root   fileValue
		err    error
	)

	decoder := encoding.NewClientEncoder(ct)

	switch ct {
	case encoding.ContentTypeJSON:
		var raw json.RawMessage
		err = decoder.Unmarshal(ctx, contents, &raw)
		format, root = &jsonFormat, jsonValue(raw)
	case encoding.ContentTypeTOML:
		var table map[string]any
		err = decoder.Unmarshal(ctx, contents, &table)
		format, root = &tomlFormat, tomlValue{value: table}
	case encoding.ContentTypeYAML:
		var node yaml.Node
		if err = decoder.Unmarshal(ctx, contents, &node); err == nil {
			err = checkOneYAMLDocument(contents)
		}

		format, root = &yamlFormat, yamlValue{node: &node}
	default:
		return nil, errors.Newf("no strict check for %s config files", ct)
	}

	if err != nil {
		return nil, errors.Wrapf(err, "reading the keys of a %s config file", ct)
	}

	return format.unknown(t, root, nil), nil
}

// checkOneYAMLDocument returns an error if contents hold anything after the first
// YAML document, which is the only one a config is decoded from. An empty document
// counts, because it may be the first one that is empty.
func checkOneYAMLDocument(contents []byte) error {
	dec := yaml.NewDecoder(bytes.NewReader(contents))

	for range 2 {
		var node yaml.Node

		if err := dec.Decode(&node); errors.Is(err, io.EOF) {
			return nil
		} else if err != nil {
			return err
		}
	}

	return errors.New("the file has more than one YAML document, and only the first is read")
}

// unknown returns the paths of the keys under value, itself at path, that decoding
// value into a t ignores.
func (f *fileFormat) unknown(t reflect.Type, value fileValue, path []string) []string {
	for t.Kind() == reflect.Pointer {
		t = t.Elem()
	}

	if t == f.raw || slices.ContainsFunc(f.selfDecoders, reflect.PointerTo(t).Implements) {
		return nil
	}

	var found []string

	switch t.Kind() {
	case reflect.Struct:
		for _, member := range value.members() {
			memberPath := append(slices.Clip(path), member.key)

			switch fieldType, known := f.field(t, member.key); {
			case !known:
				found = append(found, strings.Join(memberPath, "."))
			case fieldType != nil:
				found = append(found, f.unknown(fieldType, member.value, memberPath)...)
			}
		}
	case reflect.Map:
		for _, member := range value.members() {
			found = append(found, f.unknown(t.Elem(), member.value, append(slices.Clip(path), member.key))...)
		}
	case reflect.Slice, reflect.Array:
		for i, item := range value.items() {
			found = append(found, f.unknown(t.Elem(), item, append(slices.Clip(path), strconv.Itoa(i)))...)
		}
	default:
	}

	return found
}

// jsonValue is a JSON value whose syntax has been checked already. Its members
// are read one at a time, so that a repeated key is seen each time: encoding/json
// reads both into the field.
type jsonValue json.RawMessage

func (v jsonValue) members() []*fileMember {
	dec, ok := v.open('{')
	if !ok {
		return nil
	}

	var found []*fileMember

	for dec.More() {
		token, err := dec.Token()
		if err != nil {
			return found
		}

		key, isKey := token.(string)

		var raw json.RawMessage
		if err = dec.Decode(&raw); err != nil || !isKey {
			return found
		}

		found = append(found, &fileMember{key: key, value: jsonValue(raw)})
	}

	return found
}

func (v jsonValue) items() []fileValue {
	dec, ok := v.open('[')
	if !ok {
		return nil
	}

	var found []fileValue

	for dec.More() {
		var raw json.RawMessage
		if err := dec.Decode(&raw); err != nil {
			return found
		}

		found = append(found, jsonValue(raw))
	}

	return found
}

// open returns a decoder placed after v's opening delimiter, or false if v does
// not start with that one.
func (v jsonValue) open(delim byte) (*json.Decoder, bool) {
	trimmed := bytes.TrimSpace(v)
	if len(trimmed) == 0 || trimmed[0] != delim {
		return nil, false
	}

	dec := json.NewDecoder(bytes.NewReader(trimmed))
	_, err := dec.Token()

	return dec, err == nil
}

// tomlValue is a TOML value as the decoder reads it into an any.
type tomlValue struct {
	value any
}

func (v tomlValue) members() []*fileMember {
	table, ok := v.value.(map[string]any)
	if !ok {
		return nil
	}

	found := make([]*fileMember, 0, len(table))
	for key, value := range table {
		found = append(found, &fileMember{key: key, value: tomlValue{value: value}})
	}

	return found
}

func (v tomlValue) items() []fileValue {
	var found []fileValue

	switch list := v.value.(type) {
	case []any:
		for _, item := range list {
			found = append(found, tomlValue{value: item})
		}
	case []map[string]any:
		for _, item := range list {
			found = append(found, tomlValue{value: item})
		}
	}

	return found
}

// yamlValue is a YAML node. It is expanded only where the config's type leads,
// because an alias the decoder never followed may contain itself.
type yamlValue struct {
	node *yaml.Node
}

// resolved returns the node v stands for: what a document holds, or what an alias
// refers to.
func (v yamlValue) resolved() *yaml.Node {
	node := v.node

	for {
		switch {
		case node.Kind == yaml.DocumentNode && len(node.Content) > 0:
			node = node.Content[0]
		case node.Kind == yaml.AliasNode:
			node = node.Alias
		default:
			return node
		}
	}
}

func (v yamlValue) members() []*fileMember {
	node := v.resolved()
	if node.Kind != yaml.MappingNode {
		return nil
	}

	var found []*fileMember

	for i := 0; i+1 < len(node.Content); i += 2 {
		key, value := yamlValue{node: node.Content[i]}.resolved(), yamlValue{node: node.Content[i+1]}

		if key.ShortTag() != "!!merge" {
			found = append(found, &fileMember{key: key.Value, value: value})

			continue
		}

		// The value of << is a mapping to merge in, or a list of them.
		found = append(found, value.members()...)

		for _, item := range value.items() {
			found = append(found, item.members()...)
		}
	}

	return found
}

func (v yamlValue) items() []fileValue {
	node := v.resolved()
	if node.Kind != yaml.SequenceNode {
		return nil
	}

	found := make([]fileValue, 0, len(node.Content))
	for _, item := range node.Content {
		found = append(found, yamlValue{node: item})
	}

	return found
}

// jsonField asks encoding/json whether it has a field for key, since the rules for
// names in tags are its own and differ between its two implementations. Which
// field that is matters only for looking further inside.
func jsonField(t reflect.Type, key string) (reflect.Type, bool) {
	name, err := json.Marshal(key)
	if err != nil {
		return nil, true
	}

	dec := json.NewDecoder(strings.NewReader("{" + string(name) + ":null}"))
	dec.DisallowUnknownFields()

	if err = dec.Decode(reflect.New(t).Interface()); err != nil && strings.HasPrefix(err.Error(), "json: unknown field ") {
		return nil, false
	}

	field, _ := findField(promotedFields(t, "json", 0, nil), key)

	return field, true
}

func tomlField(t reflect.Type, key string) (reflect.Type, bool) {
	return findField(promotedFields(t, "toml", 0, nil), key)
}

// namedField is a field a key can be read into, with what decides between two of
// the same name.
type namedField struct {
	typ    reflect.Type
	name   string
	depth  int
	tagged bool
}

// promotedFields returns the fields of the struct t as encoding/json sees them, and
// the TOML decoder, which copied it: the fields of an embedded struct with no name
// in its tag are t's own. enclosing holds the types t is embedded in.
func promotedFields(t reflect.Type, tagName string, depth int, enclosing []reflect.Type) []namedField {
	if slices.Contains(enclosing, t) {
		return nil
	}

	enclosing = append(slices.Clip(enclosing), t)

	var fields []namedField

	for field := range t.Fields() {
		tag := field.Tag.Get(tagName)
		if tag == "-" || (!field.IsExported() && !field.Anonymous) {
			continue
		}

		name, tagOptions, _ := strings.Cut(tag, ",")

		structType := field.Type
		if structType.Kind() == reflect.Pointer {
			structType = structType.Elem()
		}

		embedded := (field.Anonymous && name == "") ||
			(tagName == "json" && slices.Contains(strings.Split(tagOptions, ","), "embed"))

		if embedded && structType.Kind() == reflect.Struct {
			fields = append(fields, promotedFields(structType, tagName, depth+1, enclosing)...)

			continue
		}

		tagged := name != ""
		if !tagged {
			name = field.Name
		}

		fields = append(fields, namedField{typ: field.Type, name: name, depth: depth, tagged: tagged})
	}

	return fields
}

// findField returns the type of the field key is read into: the one of that name,
// or failing that the first whose name differs only in case.
func findField(fields []namedField, key string) (reflect.Type, bool) {
	if field, ok := dominantField(fields, key); ok {
		return field, true
	}

	for i := range fields {
		if !strings.EqualFold(fields[i].name, key) {
			continue
		}

		if field, ok := dominantField(fields, fields[i].name); ok {
			return field, true
		}
	}

	return nil, false
}

// dominantField picks among the fields called name: the least deeply embedded, and
// of those the one whose tag names it. If that leaves more than one, the decoder
// ignores them all.
func dominantField(fields []namedField, name string) (reflect.Type, bool) {
	var (
		best  *namedField
		tied  bool
		field *namedField
	)

	for i := range fields {
		if field = &fields[i]; field.name != name {
			continue
		}

		switch {
		case best == nil, field.depth < best.depth, field.depth == best.depth && field.tagged && !best.tagged:
			best, tied = field, false
		case field.depth == best.depth && field.tagged == best.tagged:
			tied = true
		}
	}

	if best == nil || tied {
		return nil, false
	}

	return best.typ, true
}

// yamlField matches as the YAML decoder does: on the exact name in the tag, or the
// lower-cased field name, with the contents of a field tagged inline as t's own.
// The decoder has already refused a t in which two fields share a name.
func yamlField(t reflect.Type, key string) (reflect.Type, bool) {
	return yamlFieldAt(t, key, false)
}

func yamlFieldAt(t reflect.Type, key string, isInlined bool) (reflect.Type, bool) {
	var catchAll reflect.Type

	open := false

	for field := range t.Fields() {
		tag := field.Tag.Get("yaml")
		if tag == "" && !strings.Contains(string(field.Tag), ":") {
			// The decoder takes a tag with no key in it to be its own.
			tag = string(field.Tag)
		}

		if tag == "-" || (!field.IsExported() && !field.Anonymous) {
			continue
		}

		name, tagOptions, _ := strings.Cut(tag, ",")

		if !slices.Contains(strings.Split(tagOptions, ","), "inline") {
			if name == "" {
				name = strings.ToLower(field.Name)
			}

			if name == key {
				return field.Type, true
			}

			continue
		}

		inlined := field.Type
		for inlined.Kind() == reflect.Pointer {
			inlined = inlined.Elem()
		}

		switch {
		case inlined.Kind() == reflect.Map:
			// It gets every key that no field does, unless the struct it is in is
			// inlined itself, when the decoder forgets it.
			if !isInlined {
				catchAll, open = inlined.Elem(), true
			}
		case reflect.PointerTo(inlined).Implements(reflect.TypeFor[yaml.Unmarshaler]()):
			// It is given the whole mapping, and may read any key.
			open = true
		default:
			nested, ok := yamlFieldAt(inlined, key, true)
			if nested != nil {
				return nested, true
			}

			open = open || ok
		}
	}

	return catchAll, open
}
