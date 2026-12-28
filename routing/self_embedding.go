package routing

import (
	"fmt"
	"reflect"
)

// reflectedTags are the struct tags under which the OpenAPI reflector documents a
// field, and so descends into its type.
var reflectedTags = []string{"json", inPath, inQuery, inHeader, inCookie, "form", "formData"}

// checkSelfEmbedding panics if t, or a type documented as part of it, embeds
// itself. Both binding and the OpenAPI reflector follow embedded structs without
// end, and a stack overflow can neither be recovered nor names the type.
//
// role and routeType are what the message calls the type the route was given,
// which t may wrap.
func checkSelfEmbedding(role string, routeType, t reflect.Type) {
	if repeated := findSelfEmbedding(t); repeated != nil {
		panic(fmt.Sprintf("routing: %s type %s cannot be used, because %s embeds itself", role, routeType, repeated))
	}
}

// findSelfEmbedding returns a struct type that embeds itself, directly or through
// other embedded structs, from among t and the types the reflector reaches from
// it. It returns nil if there is none.
//
// A type reached again through a named field is not one: the reflector describes
// it by reference.
func findSelfEmbedding(t reflect.Type) reflect.Type {
	visited := map[reflect.Type]bool{}
	embedding := map[reflect.Type]bool{}
	pending := []reflect.Type{t}

	for len(pending) > 0 {
		next := pending[len(pending)-1]
		pending = pending[:len(pending)-1]

		if visited[next] {
			continue
		}

		visited[next] = true

		switch next.Kind() {
		case reflect.Pointer, reflect.Slice, reflect.Array, reflect.Map:
			pending = append(pending, next.Elem())
		case reflect.Struct:
			if repeated := repeatedEmbed(next, embedding); repeated != nil {
				return repeated
			}

			// The reflector documents such a struct as a string.
			if reflect.PointerTo(next).Implements(textUnmarshalerType) {
				continue
			}

			for f := range next.Fields() {
				if isReflected(&f) {
					pending = append(pending, f.Type)
				}
			}
		default:
		}
	}

	return nil
}

// repeatedEmbed follows the structs embedded in t, whatever their tags, and
// returns the first that is reached from inside itself. embedding holds true for
// a struct being followed and false for one already found to be sound, so a struct
// embedded in two branches is not mistaken for a repeat.
func repeatedEmbed(t reflect.Type, embedding map[reflect.Type]bool) reflect.Type {
	if inside, seen := embedding[t]; seen {
		if inside {
			return t
		}

		return nil
	}

	embedding[t] = true

	for f := range t.Fields() {
		if embedded := derefType(f.Type); f.Anonymous && embedded.Kind() == reflect.Struct {
			if repeated := repeatedEmbed(embedded, embedding); repeated != nil {
				return repeated
			}
		}
	}

	embedding[t] = false

	return nil
}

// isReflected reports whether the reflector descends into the type of f.
func isReflected(f *reflect.StructField) bool {
	if f.Anonymous && derefType(f.Type).Kind() == reflect.Struct {
		return f.Tag.Get("json") != "-"
	}

	if !f.IsExported() {
		return false
	}

	for _, name := range reflectedTags {
		if tag, ok := f.Tag.Lookup(name); ok && tag != "-" {
			return true
		}
	}

	return false
}
