/*
Package nilcheck answers whether an interface value has anything behind it.

A plain `== nil` is false for an interface holding a nil pointer, which is what a
caller passes when it hands over a concrete-typed variable it never built. The
value then panics at its first use, far from the mistake.
*/
package nilcheck

import "reflect"

// IsNil reports whether v is nil, including a typed nil held in an interface.
func IsNil(v any) bool {
	if v == nil {
		return true
	}

	rv := reflect.ValueOf(v)

	switch rv.Kind() {
	case reflect.Pointer, reflect.Interface, reflect.Map, reflect.Slice, reflect.Func, reflect.Chan:
		return rv.IsNil()
	default:
		return false
	}
}
