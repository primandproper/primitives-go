package config

import (
	"context"
	"reflect"
	"slices"
	"strconv"
	"strings"

	"github.com/primandproper/primitives-go/v3/encoding"
	"github.com/primandproper/primitives-go/v3/errors"
)

// WithStrict makes a loader fail if it is given a setting that no field of the
// config reads: a key in the file, or a set environment variable that starts with
// the WithPrefix prefix. allowed names variables, in full, that share the prefix
// and are not settings. Repeated uses add up.
//
// The error names every such setting, a key by its full path ("db.wait",
// "servers.0.wait") and a variable by its name, and never shows a value. It comes
// before any other complaint about the environment, so a misspelled variable is
// named rather than reported as a required one that is missing.
//
// Without WithPrefix the environment is not checked, because nothing says which
// variables are meant for the config. A .env file is held to the same rule as the
// process environment.
//
// A variable for a field inside a nil pointer is known, whether or not that part
// of the config is used. One for an element of a slice of structs is known if the
// loader would reach that element: FOO_1_BAR is not read when nothing sets element
// 0. What a type that decodes itself does with the keys it is given is its own
// business, and they are not checked.
//
// A YAML file with more than one document is refused too, because only the first
// is read. JSON and TOML have no such thing.
//
// Some settings that are there on purpose are refused as well:
//
//   - A variable used only inside the value of another, which a field tagged
//     `,expand` reads: APP_HOST, in APP_BASE=http://${APP_HOST}. Name it in allowed.
//   - A variable Kubernetes adds to a pod for each Service in its namespace. A
//     Service called app gets APP_SERVICE_HOST, APP_PORT and others, which the
//     prefix APP_ covers. Set enableServiceLinks: false on the pod, or name them in
//     allowed.
//   - A YAML key that exists only to hold an anchor, such as x-common: &common.
//     allowed is for variables only, so put the anchor on the first value that uses
//     it.
func WithStrict(allowed ...string) Option {
	return func(o *options) {
		o.strict = true
		o.allowed = append(o.allowed, allowed...)
	}
}

// checkEnvironment returns an error naming the variables in environment that
// carry the prefix and that no field of cfg reads, if o is strict.
func checkEnvironment(cfg any, o *options, environment map[string]string) error {
	return unknownSettingsError(nil, unknownVariables(cfg, o, environment))
}

// checkFile returns an error naming the keys in contents and the variables in
// environment that no field of a T reads, if o is strict.
//
// It decodes contents into a T of its own first. That way the walk over the file
// only ever sees one that decodes, which is what bounds it, and a slice of structs
// has the length the file gives it.
func checkFile[T any](ctx context.Context, o *options, contents []byte, ct encoding.ContentType, environment map[string]string) error {
	if !o.strict {
		return nil
	}

	cfg := new(T)
	if err := decodeFile(ctx, contents, ct, cfg); err != nil {
		return err
	}

	keys, err := unknownKeys(ctx, contents, ct, reflect.TypeFor[T]())
	if err != nil {
		return err
	}

	return unknownSettingsError(keys, unknownVariables(cfg, o, environment))
}

// unknownSettingsError names the settings nothing reads, or is nil if there are
// none.
func unknownSettingsError(keys, variables []string) error {
	var found []string

	for _, group := range []*struct {
		label string
		names []string
	}{
		{label: "file keys", names: keys},
		{label: "environment variables", names: variables},
	} {
		if len(group.names) == 0 {
			continue
		}

		slices.Sort(group.names)

		quoted := make([]string, 0, len(group.names))
		for _, name := range slices.Compact(group.names) {
			quoted = append(quoted, strconv.Quote(name))
		}

		found = append(found, group.label+" "+strings.Join(quoted, ", "))
	}

	if len(found) == 0 {
		return nil
	}

	return errors.Newf("no field of the config reads these settings: %s", strings.Join(found, "; "))
}

// unknownVariables returns the variables that carry o's prefix, are not allowed,
// and are read by no field of cfg, a pointer to a struct.
func unknownVariables(cfg any, o *options, environment map[string]string) []string {
	if !o.strict || o.prefix == "" {
		return nil
	}

	v := reflect.Indirect(reflect.ValueOf(cfg))
	if v.Kind() != reflect.Struct {
		// Not something the parser accepts either, and its error says so.
		return nil
	}

	var unknown []string

	for name := range environment {
		if !strings.HasPrefix(name, o.prefix) || slices.Contains(o.allowed, name) {
			continue
		}

		m := variableMatcher{environment: environment, name: name}
		if !m.readByStruct(v, o.prefix, nil) {
			unknown = append(unknown, name)
		}
	}

	return unknown
}

// variableMatcher finds whether the environment parser would read one variable. It
// follows only the fields whose prefix the name starts with, so it ends on a type
// that refers to itself.
type variableMatcher struct {
	environment map[string]string
	name        string
}

// readByStruct reports whether a field of the struct v, whose variables start with
// prefix, reads the variable. enclosing holds the types v was reached through with
// no prefix added since, which are the ones that could repeat forever.
func (m *variableMatcher) readByStruct(v reflect.Value, prefix string, enclosing []reflect.Type) bool {
	t := v.Type()
	if slices.Contains(enclosing, t) {
		return false
	}

	enclosing = append(slices.Clip(enclosing), t)

	for i := range t.NumField() {
		field := t.Field(i)
		if !field.IsExported() {
			continue
		}

		key, tagOptions, _ := strings.Cut(field.Tag.Get("env"), ",")
		ignored := key == "-" || slices.Contains(strings.Split(tagOptions, ","), "-")

		if key != "" && !ignored && m.name == prefix+key {
			return true
		}

		nested := prefix + field.Tag.Get("envPrefix")
		if !strings.HasPrefix(m.name, nested) {
			continue
		}

		around := enclosing
		if nested != prefix {
			around = nil
		}

		if m.readByNested(v.Field(i), nested, ignored, around) {
			return true
		}
	}

	return false
}

// readByNested reports whether the variable is read by something inside the field
// value v. The parser looks inside a struct, a pointer to one and a slice of them,
// and nothing else.
func (m *variableMatcher) readByNested(v reflect.Value, prefix string, ignored bool, enclosing []reflect.Type) bool {
	t := v.Type()

	switch {
	case t.Kind() == reflect.Struct:
		// The parser reads an anonymous struct type without looking at the field's
		// env tag, so env:"-" does not stop it.
		return (!ignored || t.Name() == "") && m.readByStruct(v, prefix, enclosing)
	case t.Kind() == reflect.Pointer && t.Elem().Kind() == reflect.Struct:
		// Nor does env:"-" stop it at a pointer that something else has set.
		if v.IsNil() {
			if ignored {
				return false
			}

			v = reflect.New(t.Elem())
		}

		return m.readByStruct(v.Elem(), prefix, enclosing)
	case ignored:
		return false
	case isStructSlice(t):
		return m.readByElement(v, t.Elem(), prefix)
	case t.Kind() == reflect.Pointer && isStructSlice(t.Elem()):
		// The parser starts a slice behind a pointer over, whatever it held.
		return m.readByElement(reflect.Zero(t.Elem()), t.Elem().Elem(), prefix)
	default:
		return false
	}
}

func isStructSlice(t reflect.Type) bool {
	return t.Kind() == reflect.Slice && t.Elem().Kind() == reflect.Struct
}

// readByElement reports whether an element of the slice v reads the variable.
// Element 2's variables start with PREFIX_2_. The parser reads as many elements as
// the slice holds already, or as many as have a variable counting up from 0,
// whichever is more.
func (m *variableMatcher) readByElement(v reflect.Value, elem reflect.Type, prefix string) bool {
	if prefix != "" && !strings.HasSuffix(prefix, "_") {
		prefix += "_"
	}

	rest, ok := strings.CutPrefix(m.name, prefix)
	if !ok {
		return false
	}

	digits, _, ok := strings.Cut(rest, "_")
	if !ok {
		return false
	}

	index, err := strconv.Atoi(digits)
	if err != nil || index < 0 || strconv.Itoa(index) != digits {
		return false
	}

	element := reflect.Zero(elem)

	if index < v.Len() {
		element = v.Index(index)
	} else {
		for i := range index {
			if !m.anyVariable(elementPrefix(prefix, i)) {
				return false
			}
		}
	}

	return m.readByStruct(element, elementPrefix(prefix, index), nil)
}

func elementPrefix(prefix string, index int) string {
	return prefix + strconv.Itoa(index) + "_"
}

func (m *variableMatcher) anyVariable(prefix string) bool {
	for name := range m.environment {
		if strings.HasPrefix(name, prefix) {
			return true
		}
	}

	return false
}
