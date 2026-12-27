package routing

import (
	"encoding"
	"encoding/json"
	"encoding/xml"
	"go/token"
	"reflect"
	"slices"
	"unicode"
	"unicode/utf8"

	"github.com/BurntSushi/toml"
	"github.com/fxamacker/cbor/v2"
	"go.yaml.in/yaml/v4"
)

// ignoredValue takes the place of a parameter field in the type a body is
// decoded into. It accepts any value, in every format the encoding package
// decodes, and keeps none of it.
//
// The field is replaced rather than left out so that the body may still name it:
// a JSON request is refused for a field its destination lacks.
type ignoredValue struct{}

var (
	_ json.Unmarshaler         = (*ignoredValue)(nil)
	_ xml.Unmarshaler          = (*ignoredValue)(nil)
	_ xml.UnmarshalerAttr      = (*ignoredValue)(nil)
	_ yaml.Unmarshaler         = (*ignoredValue)(nil)
	_ toml.Unmarshaler         = (*ignoredValue)(nil)
	_ cbor.Unmarshaler         = (*ignoredValue)(nil)
	_ encoding.TextUnmarshaler = (*ignoredValue)(nil)
)

func (*ignoredValue) UnmarshalJSON([]byte) error { return nil }

func (*ignoredValue) UnmarshalXML(d *xml.Decoder, _ xml.StartElement) error { return d.Skip() }

func (*ignoredValue) UnmarshalXMLAttr(xml.Attr) error { return nil }

func (*ignoredValue) UnmarshalYAML(*yaml.Node) error { return nil }

func (*ignoredValue) UnmarshalTOML(any) error { return nil }

func (*ignoredValue) UnmarshalCBOR([]byte) error { return nil }

// UnmarshalText is what XML character data is given to.
func (*ignoredValue) UnmarshalText([]byte) error { return nil }

// selfDecoders are the interfaces through which a type takes over its own
// decoding, in any format the encoding package decodes. The one encoding/json/v2
// adds is in body_shape_jsonv2.go.
var selfDecoders = []reflect.Type{
	reflect.TypeFor[json.Unmarshaler](),
	reflect.TypeFor[xml.Unmarshaler](),
	reflect.TypeFor[yaml.Unmarshaler](),
	reflect.TypeFor[interface {
		UnmarshalYAML(unmarshal func(any) error) error
	}](),
	reflect.TypeFor[toml.Unmarshaler](),
	reflect.TypeFor[cbor.Unmarshaler](),
	reflect.TypeFor[encoding.TextUnmarshaler](),
	reflect.TypeFor[encoding.BinaryUnmarshaler](),
}

// decodesItself reports whether t, or a pointer to it, implements any of
// selfDecoders.
func decodesItself(t reflect.Type) bool {
	return slices.ContainsFunc(selfDecoders, reflect.PointerTo(t).Implements)
}

// bodyShape is a stand-in for a struct type that a body is decoded into, so that
// no value the body gives a parameter field can fail the decode.
//
// typ has the struct's fields in the struct's order, under the same names and
// tags, so a decoder resolves a name in the body to the same field in either. A
// parameter field is an ignoredValue, and an embedded struct is a stand-in of its
// own.
type bodyShape struct {
	typ    reflect.Type
	fields []bodyShapeField
}

// bodyShapeField is a field to copy from the stand-in to the struct.
type bodyShapeField struct {
	// embedded is the stand-in for an embedded struct, or nil for a field that is
	// copied whole.
	embedded *bodyShape
	index    int
}

// newBodyShape builds the stand-in for t, a struct or a pointer to one. It returns
// nil if there cannot be one that decodes as t does: if t or a struct embedded in
// it decodes itself, or if t embeds an unexported struct that reflection cannot
// allocate or cannot rename. A body is then decoded into t.
func newBodyShape(t reflect.Type) *bodyShape {
	if t.Kind() == reflect.Pointer {
		t = t.Elem()
	}

	if t.Kind() != reflect.Struct || decodesItself(t) {
		return nil
	}

	shape := &bodyShape{}
	fields := make([]reflect.StructField, 0, t.NumField())

	for i := range t.NumField() {
		f := t.Field(i)

		if f.Anonymous && derefType(f.Type).Kind() == reflect.Struct {
			embedded := newBodyShape(f.Type)
			if embedded == nil || !exportEmbedded(t, &f) {
				return nil
			}

			f.Type = embedded.typeLike(f.Type)
			fields = append(fields, f)
			shape.fields = append(shape.fields, bodyShapeField{index: i, embedded: embedded})

			continue
		}

		// Decoders give embedding a meaning only for a struct, and StructOf cannot
		// embed most types that have methods.
		f.Anonymous = false

		if _, _, isParam := paramLocation(f.Tag); isParam && f.IsExported() {
			f.Type = reflect.TypeFor[ignoredValue]()
		} else if f.IsExported() {
			shape.fields = append(shape.fields, bodyShapeField{index: i})
		}

		fields = append(fields, f)
	}

	shape.typ = reflect.StructOf(fields)

	return shape
}

// exportEmbedded gives f, an embedded struct field of t, an exported name, because
// StructOf cannot embed under an unexported one. Only the first letter's case
// changes, which no decoder distinguishes for an embedded struct. It reports false
// if there is no such name, or if f is a pointer, which decoding could not
// allocate in t.
func exportEmbedded(t reflect.Type, f *reflect.StructField) bool {
	if f.IsExported() {
		return true
	}

	if f.Type.Kind() == reflect.Pointer {
		return false
	}

	first, size := utf8.DecodeRuneInString(f.Name)
	name := string(unicode.ToUpper(first)) + f.Name[size:]

	for field := range t.Fields() {
		if field.Name == name {
			return false
		}
	}

	f.Name, f.PkgPath = name, ""

	return token.IsExported(name)
}

// typeLike is the stand-in's type, or a pointer to it if t is a pointer.
func (s *bodyShape) typeLike(t reflect.Type) reflect.Type {
	if t.Kind() == reflect.Pointer {
		return reflect.PointerTo(s.typ)
	}

	return s.typ
}

// decode calls decodeInto with a pointer to a new stand-in, then copies what it
// decoded to dest, which is left alone if it fails.
func (s *bodyShape) decode(dest reflect.Value, decodeInto func(any) error) error {
	decoded := reflect.New(s.typeLike(dest.Type()))
	if err := decodeInto(decoded.Interface()); err != nil {
		return err
	}

	s.copyTo(dest, decoded.Elem())

	return nil
}

// copyTo sets the body fields of dest from decoded, a value of the stand-in. A nil
// pointer is left nil, and one that decoding allocated is allocated in dest.
func (s *bodyShape) copyTo(dest, decoded reflect.Value) {
	if decoded.Kind() == reflect.Pointer {
		if decoded.IsNil() {
			return
		}

		if dest.IsNil() {
			dest.Set(reflect.New(dest.Type().Elem()))
		}

		dest, decoded = dest.Elem(), decoded.Elem()
	}

	for _, f := range s.fields {
		if f.embedded != nil {
			f.embedded.copyTo(dest.Field(f.index), decoded.Field(f.index))

			continue
		}

		dest.Field(f.index).Set(decoded.Field(f.index))
	}
}
