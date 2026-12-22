package config_test

import (
	"reflect"
	"testing"
	"time"

	"github.com/primandproper/primitives-go/v3/config"
)

// The test in this file holds every config type in the module to the rule
// config.Duration exists for: a duration field is a config.Duration, so it is
// a duration string in every format. A bare time.Duration is integer
// nanoseconds in JSON and a string everywhere else.

var (
	durationType     = reflect.TypeFor[config.Duration]()
	bareDurationType = reflect.TypeFor[time.Duration]()
)

// isDuration reports whether typ is a config.Duration or a pointer to one.
func isDuration(typ reflect.Type) bool {
	if typ.Kind() == reflect.Pointer {
		typ = typ.Elem()
	}

	return typ == durationType
}

// holdsBareDuration reports whether typ is a time.Duration, or a container of
// them.
func holdsBareDuration(typ reflect.Type) bool {
	for typ.Kind() == reflect.Pointer || typ.Kind() == reflect.Slice || typ.Kind() == reflect.Array || typ.Kind() == reflect.Map {
		if typ.Kind() == reflect.Map && holdsBareDuration(typ.Key()) {
			return true
		}

		typ = typ.Elem()
	}

	return typ == bareDurationType
}

func TestConfigConformance_Durations(T *testing.T) {
	T.Parallel()

	for _, c := range configTypes {
		T.Run(c.name(), func(t *testing.T) {
			t.Parallel()

			walkFields(reflect.TypeOf(c.zero), func(owner reflect.Type, field *reflect.StructField) {
				if holdsBareDuration(field.Type) {
					t.Errorf("%s.%s is a %s; make it a config.Duration, which is a duration string in JSON as in every other format", owner, field.Name, field.Type)
				}
			})
		})
	}
}

func TestHoldsBareDuration(t *testing.T) {
	t.Parallel()

	for _, typ := range []reflect.Type{
		bareDurationType,
		reflect.TypeFor[*time.Duration](),
		reflect.TypeFor[[]time.Duration](),
		reflect.TypeFor[map[string]time.Duration](),
		reflect.TypeFor[map[time.Duration]string](),
		reflect.TypeFor[[2]*time.Duration](),
	} {
		if !holdsBareDuration(typ) {
			t.Errorf("%s holds a bare duration", typ)
		}
	}

	for _, typ := range []reflect.Type{
		durationType,
		reflect.TypeFor[*config.Duration](),
		reflect.TypeFor[[]config.Duration](),
		reflect.TypeFor[int64](),
		reflect.TypeFor[time.Time](),
	} {
		if holdsBareDuration(typ) {
			t.Errorf("%s holds no bare duration", typ)
		}
	}
}
