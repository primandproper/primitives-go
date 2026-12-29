package cfgnorm

import (
	"reflect"

	"github.com/primandproper/primitives-go/v3/errors"
)

// UnconfiguredToNil releases the pointer sub-config fields of cfg that hold
// nothing the operator supplied.
//
// It is ZeroToNil scaled up one level, and it exists because ZeroToNil stops
// working once a sub-config stops being a leaf. `env:",init"` recurses:
// allocating *databasecfg.Config also allocates the `,init` pointers nested
// inside it, so the outer struct is not zero even though nothing was
// configured. Under a plain ZeroToNil that reads as "the operator configured
// this", which at a composition root means every subsystem is switched on by
// the act of parsing.
//
// So a sub-config counts as unconfigured when every field in it is either zero
// or a pointer to a struct that is itself unconfigured, however deep. For a
// leaf config that is the same check ZeroToNil makes.
//
// Defaults do not enter into it. This module's configs declare none in struct
// tags — their defaults come from WithDefaults, which is applied to a copy
// after this has run — so parsing an empty environment fills in nothing for
// this to mistake for configuration. A type that does declare a default in a
// tag is filled in by the parse, and is kept.
//
// A sub-config the operator did fill in — in a file, in the environment, or by
// assignment afterwards — holds a non-zero field somewhere and is left alone.
//
// cfg must be a non-nil pointer to a struct. Only its own pointer-to-struct
// fields are considered; normalizing further down is each sub-config's own
// business, and it happens in their ValidateWithContext.
func UnconfiguredToNil(cfg any) error {
	v := reflect.ValueOf(cfg)
	if v.Kind() != reflect.Pointer || v.IsNil() || v.Elem().Kind() != reflect.Struct {
		return errors.New("cfgnorm: UnconfiguredToNil needs a non-nil pointer to a struct")
	}

	for _, field := range v.Elem().Fields() {
		if !field.CanSet() || field.Kind() != reflect.Pointer || field.IsNil() || field.Type().Elem().Kind() != reflect.Struct {
			continue
		}

		if unconfigured(field) {
			field.SetZero()
		}
	}

	return nil
}

// unconfigured reports whether v holds nothing but zero values and pointers to
// structs that themselves hold nothing.
func unconfigured(v reflect.Value) bool {
	switch v.Kind() {
	case reflect.Pointer:
		if v.IsNil() {
			return true
		}

		if v.Type().Elem().Kind() != reflect.Struct {
			return false
		}

		return unconfigured(v.Elem())
	case reflect.Struct:
		for _, field := range v.Fields() {
			if !unconfigured(field) {
				return false
			}
		}

		return true
	default:
		return v.IsZero()
	}
}
