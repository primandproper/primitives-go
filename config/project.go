package config

import (
	"reflect"

	"github.com/primandproper/primitives-go/v3/errors"
)

// secretHandling says what a projection does with each Secret it meets.
type secretHandling int

const (
	// omitSecrets removes every Secret field, so no format writes its key.
	omitSecrets secretHandling = iota
	// revealSecrets turns every Secret into a plain string holding its value.
	revealSecrets
)

var (
	secretType = reflect.TypeFor[Secret]()
	stringType = reflect.TypeFor[string]()
)

// projectSecrets returns cfg as a value of a type derived from cfg's own, in
// which every Secret, however deeply nested, has been removed or replaced by a
// string holding its value. It is how the render functions write a config
// without its secrets in all three formats — TOML has no tag that leaves a
// field out, so the field has to be gone from the type — and how they write one
// with its secrets when asked.
//
// The derived types are built with reflect.StructOf. Field names and tags are
// carried over, so every encoder names and omits fields exactly as it would
// have on cfg; a type that holds no Secret is reused as it is, keeping its own
// marshalers. What cannot be carried over is a method of a struct that holds a
// Secret, which is why it is a projection for encoding and nothing else. A
// shape reflect cannot rebuild — a recursive type that holds a Secret, a map
// keyed by one, an unexported embedded struct — is reported as an error.
func projectSecrets(cfg any, handling secretHandling) (any, error) {
	p := &projector{handling: handling, types: map[reflect.Type]*projection{}}

	src := reflect.ValueOf(cfg)
	if !src.IsValid() {
		return cfg, nil
	}

	projected, err := p.project(src.Type())
	if err != nil {
		return nil, err
	}

	switch projected.typ {
	case src.Type():
		return cfg, nil
	case nil:
		return nil, errors.Newf("config: cannot project a bare %s", src.Type())
	}

	dst := reflect.New(projected.typ).Elem()
	p.copy(dst, src)

	return dst.Interface(), nil
}

// projection is a type's derived counterpart.
type projection struct {
	// typ is the derived type, or nil when the type is removed outright.
	typ reflect.Type
	// fields maps, for a struct, each derived field to the original's index.
	fields []int
}

type projector struct {
	types    map[reflect.Type]*projection
	handling secretHandling
}

// holdsSecret reports whether a Secret is reachable from typ. A type already
// being visited contributes nothing more, which is what stops a recursive type
// from recursing forever; the result is not cached for that reason.
func holdsSecret(typ reflect.Type, visiting map[reflect.Type]bool) bool {
	if typ == secretType {
		return true
	}

	if visiting[typ] {
		return false
	}

	visiting[typ] = true
	defer delete(visiting, typ)

	switch typ.Kind() {
	case reflect.Pointer, reflect.Slice, reflect.Array:
		return holdsSecret(typ.Elem(), visiting)
	case reflect.Map:
		return holdsSecret(typ.Key(), visiting) || holdsSecret(typ.Elem(), visiting)
	case reflect.Struct:
		for field := range typ.Fields() {
			if holdsSecret(field.Type, visiting) {
				return true
			}
		}
	}

	return false
}

func (p *projector) project(typ reflect.Type) (*projection, error) {
	if projected, seen := p.types[typ]; seen {
		if projected == nil {
			return nil, errors.Newf("config: %s refers to itself and holds a Secret", typ)
		}

		return projected, nil
	}

	if !holdsSecret(typ, map[reflect.Type]bool{}) {
		projected := &projection{typ: typ}
		p.types[typ] = projected

		return projected, nil
	}

	if typ == secretType {
		projected := &projection{}
		if p.handling == revealSecrets {
			projected.typ = stringType
		}

		p.types[typ] = projected

		return projected, nil
	}

	// Marked in progress, so a type that reaches itself is caught above.
	p.types[typ] = nil

	projected, err := p.projectComposite(typ)
	if err != nil {
		return nil, err
	}

	p.types[typ] = projected

	return projected, nil
}

func (p *projector) projectComposite(typ reflect.Type) (*projection, error) {
	if typ.Kind() == reflect.Struct {
		return p.projectStruct(typ)
	}

	if typ.Kind() == reflect.Map && holdsSecret(typ.Key(), map[reflect.Type]bool{}) {
		return nil, errors.Newf("config: %s is keyed by a Secret", typ)
	}

	elem, err := p.project(typ.Elem())
	if err != nil {
		return nil, err
	}

	if elem.typ == nil {
		// A pointer to, or a collection of, nothing but secrets goes with them.
		return &projection{}, nil
	}

	switch typ.Kind() {
	case reflect.Pointer:
		return &projection{typ: reflect.PointerTo(elem.typ)}, nil
	case reflect.Slice:
		return &projection{typ: reflect.SliceOf(elem.typ)}, nil
	case reflect.Array:
		return &projection{typ: reflect.ArrayOf(typ.Len(), elem.typ)}, nil
	case reflect.Map:
		return &projection{typ: reflect.MapOf(typ.Key(), elem.typ)}, nil
	default:
		return nil, errors.Newf("config: cannot project %s", typ)
	}
}

func (p *projector) projectStruct(typ reflect.Type) (*projection, error) {
	var (
		fields  []reflect.StructField
		indexes []int
	)

	for i := range typ.NumField() {
		field := typ.Field(i)

		if !field.IsExported() {
			embedded := field.Type
			if embedded.Kind() == reflect.Pointer {
				embedded = embedded.Elem()
			}

			// Encoders promote the exported fields of an unexported embedded
			// struct, and StructOf cannot declare one. Anything else unexported
			// is invisible to every encoder, and is dropped.
			if field.Anonymous && embedded.Kind() == reflect.Struct {
				return nil, errors.Newf("config: %s embeds the unexported %s", typ, field.Type)
			}

			continue
		}

		projected, err := p.project(field.Type)
		if err != nil {
			return nil, err
		}

		if projected.typ == nil {
			continue
		}

		fields = append(fields, reflect.StructField{
			Name:      field.Name,
			Type:      projected.typ,
			Tag:       field.Tag,
			Anonymous: field.Anonymous,
		})
		indexes = append(indexes, i)
	}

	derived, err := structOf(typ, fields)
	if err != nil {
		return nil, err
	}

	return &projection{typ: derived, fields: indexes}, nil
}

// structOf is reflect.StructOf, which panics on what it does not support —
// chiefly an embedded type with methods, other than as a struct's only field.
func structOf(original reflect.Type, fields []reflect.StructField) (derived reflect.Type, err error) {
	defer func() {
		if recovered := recover(); recovered != nil {
			err = errors.Newf("config: cannot project %s: %v", original, recovered)
		}
	}()

	return reflect.StructOf(fields), nil
}

// copy fills dst, of src's derived type, from src.
func (p *projector) copy(dst, src reflect.Value) {
	projected := p.types[src.Type()]

	if projected.typ == src.Type() {
		dst.Set(src)

		return
	}

	switch src.Kind() {
	case reflect.String:
		// Only a Secret is projected to anything other than itself, and
		// reflect's String is its underlying value, not its String method.
		dst.SetString(src.String())
	case reflect.Pointer:
		if src.IsNil() {
			return
		}

		elem := reflect.New(dst.Type().Elem())
		p.copy(elem.Elem(), src.Elem())
		dst.Set(elem)
	case reflect.Slice:
		if src.IsNil() {
			return
		}

		dst.Set(reflect.MakeSlice(dst.Type(), src.Len(), src.Len()))

		for i := range src.Len() {
			p.copy(dst.Index(i), src.Index(i))
		}
	case reflect.Array:
		for i := range src.Len() {
			p.copy(dst.Index(i), src.Index(i))
		}
	case reflect.Map:
		if src.IsNil() {
			return
		}

		dst.Set(reflect.MakeMapWithSize(dst.Type(), src.Len()))

		for entry := src.MapRange(); entry.Next(); {
			value := reflect.New(dst.Type().Elem()).Elem()
			p.copy(value, entry.Value())
			dst.SetMapIndex(entry.Key(), value)
		}
	case reflect.Struct:
		for to, from := range projected.fields {
			p.copy(dst.Field(to), src.Field(from))
		}
	}
}
