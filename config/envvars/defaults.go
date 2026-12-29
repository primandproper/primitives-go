package envvars

import (
	"fmt"
	"maps"
	"reflect"
	"slices"
	"strings"
	"time"

	"github.com/primandproper/primitives-go/v3/internal/duration"
	reflast "github.com/primandproper/primitives-go/v3/reflection/ast"
)

// withDefaultsMethod is the method a configuration struct in this module
// declares to say what its unset fields become: `func (c T) WithDefaults() T`.
const withDefaultsMethod = "WithDefaults"

// runtimeDefaults reads the default of every field reachable from values, keyed
// by the same field paths Collect reports: the value's type name, then the
// field names down to the field.
//
// It is the other half of what the source walk cannot see. A default written
// as a struct tag is right there in the source; one applied by a WithDefaults
// method is code, and the only way to learn what it does is to run it. So the
// caller hands over a value of each configuration struct — its zero value,
// usually — and every struct along the way that has a WithDefaults method is
// replaced by what that method returns. Whatever is left non-zero is a default.
//
// A nil pointer to a struct is walked as that struct's zero value, which is
// what `env:",init"` allocates in its place, so a sub-config's defaults are
// stated whether or not the value handed over had one.
func runtimeDefaults(values []any) map[string]string {
	defaults := map[string]string{}

	for _, value := range values {
		v := reflect.ValueOf(value)
		for v.Kind() == reflect.Pointer && !v.IsNil() {
			v = v.Elem()
		}

		if v.Kind() != reflect.Struct {
			continue
		}

		collectDefaults(v, v.Type().Name(), defaults, map[reflect.Type]bool{})
	}

	return defaults
}

// collectDefaults records the defaults of the struct v, reached at path.
func collectDefaults(v reflect.Value, path string, into map[string]string, ancestors map[reflect.Type]bool) {
	t := v.Type()
	if ancestors[t] {
		return
	}

	ancestors[t] = true
	defer delete(ancestors, t)

	v = applyWithDefaults(v)

	for i := range t.NumField() {
		field := t.Field(i)
		if !field.IsExported() || reflast.GetTagValue(string(field.Tag), "env") == "-" {
			continue
		}

		fieldPath := path + "." + field.Name
		fieldValue := v.Field(i)

		switch {
		case fieldValue.Kind() == reflect.Struct:
			collectDefaults(fieldValue, fieldPath, into, ancestors)
		case fieldValue.Kind() == reflect.Pointer && field.Type.Elem().Kind() == reflect.Struct:
			if fieldValue.IsNil() {
				fieldValue = reflect.New(field.Type.Elem())
			}

			collectDefaults(fieldValue.Elem(), fieldPath, into, ancestors)
		default:
			if rendered, ok := renderDefault(fieldValue); ok {
				into[fieldPath] = rendered
			}
		}
	}
}

// applyWithDefaults returns what v's WithDefaults method makes of it, or v
// itself when its type has no such method. The method is called on a copy, so
// one declared on the pointer is reachable too and v is never written.
func applyWithDefaults(v reflect.Value) reflect.Value {
	addressable := reflect.New(v.Type())
	addressable.Elem().Set(v)

	method := addressable.MethodByName(withDefaultsMethod)
	if !method.IsValid() {
		return v
	}

	methodType := method.Type()
	if methodType.NumIn() != 0 || methodType.NumOut() != 1 || methodType.Out(0) != v.Type() {
		return v
	}

	return method.Call(nil)[0]
}

// renderDefault spells a defaulted value the way the environment would set it,
// reporting false for a value left at zero, which is no default at all.
func renderDefault(v reflect.Value) (string, bool) {
	if v.Kind() == reflect.Pointer {
		if v.IsNil() {
			return "", false
		}

		// A pointer that WithDefaults set is a default even when what it points
		// at is zero: that is the whole reason such a field is a pointer.
		rendered, _ := renderValue(v.Elem())

		return rendered, true
	}

	if v.IsZero() {
		return "", false
	}

	return renderValue(v)
}

// renderValue spells v in the syntax caarlos0/env parses back into it. A
// config.Duration is spelled as a time.Duration is, rather than by its String.
func renderValue(v reflect.Value) (string, bool) {
	if v.Type() == reflect.TypeFor[time.Duration]() || v.Type() == reflect.TypeFor[duration.Duration]() {
		return formatDuration(time.Duration(v.Int())), true
	}

	switch v.Kind() {
	case reflect.Slice, reflect.Array:
		parts := make([]string, 0, v.Len())
		for i := range v.Len() {
			part, _ := renderValue(v.Index(i))
			parts = append(parts, part)
		}

		return strings.Join(parts, ","), true
	case reflect.Map:
		entries := make(map[string]string, v.Len())
		for iter := v.MapRange(); iter.Next(); {
			key, _ := renderValue(iter.Key())
			value, _ := renderValue(iter.Value())
			entries[key] = value
		}

		parts := make([]string, 0, len(entries))
		for _, key := range slices.Sorted(maps.Keys(entries)) {
			parts = append(parts, key+":"+entries[key])
		}

		return strings.Join(parts, ","), true
	default:
		if stringer, ok := v.Interface().(fmt.Stringer); ok {
			return stringer.String(), true
		}

		return fmt.Sprint(v.Interface()), true
	}
}

// formatDuration drops the zero units time.Duration.String spells out, so an
// hour reads as 1h rather than 1h0m0s. Both parse to the same duration.
func formatDuration(d time.Duration) string {
	s := d.String()

	if strings.HasSuffix(s, "m0s") {
		s = strings.TrimSuffix(s, "0s")
	}

	if strings.HasSuffix(s, "h0m") {
		s = strings.TrimSuffix(s, "0m")
	}

	return s
}
