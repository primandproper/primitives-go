package config_test

import (
	"encoding"
	"encoding/json"
	"fmt"
	"go/ast"
	"go/parser"
	"go/token"
	"io/fs"
	"path/filepath"
	"reflect"
	"slices"
	"strconv"
	"strings"
	"testing"
	"time"

	"github.com/primandproper/primitives-go/v3/config"
	encodingpkg "github.com/primandproper/primitives-go/v3/encoding"

	validation "github.com/go-ozzo/ozzo-validation/v4"
	"github.com/shoenig/test"
	"github.com/shoenig/test/must"
)

// The tests in this file hold every config type in the module to one
// convention, which CLAUDE.md states in full:
//
//   - no default lives in an envDefault tag;
//   - WithDefaults is a value method returning a copy, it never writes to its
//     receiver, and it defaults every sub-config that has defaults of its own;
//   - the zero value validates, unless a field is one only an operator can
//     choose;
//   - loading from the environment, loading from a file, and building by hand
//     produce the same config when the same fields are set;
//   - every credential is a config.Secret, and no output shows one
//     (conformance_secrets_test.go);
//   - every duration is a config.Duration, never a bare time.Duration
//     (conformance_durations_test.go).
//
// They live here rather than in each config package because the point is that
// no package is exempt, and a table in one place is the only way to see that.

// moduleRoot is this module's root, relative to this package.
const moduleRoot = ".."

// modulePath is this module's import path.
const modulePath = "github.com/primandproper/primitives-go/v3"

// withDefaultsName is the method every config with defaults declares.
const withDefaultsName = "WithDefaults"

// maxDepth bounds the reflection walks, which follow pointers.
const maxDepth = 12

type conformanceCase struct {
	zero any
	// operatorRequired says why the zero value cannot validate: a field only
	// an operator can fill in. Empty means the zero value must validate.
	operatorRequired string
	// selectiveSubDefaults says why WithDefaults defaults only some of the
	// sub-configs that have defaults. Empty means it must default them all.
	selectiveSubDefaults string
}

func (c conformanceCase) name() string {
	t := reflect.TypeOf(c.zero)

	return strings.TrimPrefix(t.PkgPath(), modulePath+"/") + "." + t.Name()
}

func TestConfigConformance_EveryConfigTypeIsListed(t *testing.T) {
	t.Parallel()

	listed := map[string]bool{}
	for _, c := range configTypes {
		listed[c.name()] = true
	}

	declared := declaredConfigTypes(t)
	must.SliceNotEmpty(t, declared)

	for _, name := range declared {
		test.True(t, listed[name], test.Sprintf("%s declares ValidateWithContext but is not in configTypes", name))
	}
}

// declaredConfigTypes returns every type in the module, outside tests,
// testdata and mocks, with a ValidateWithContext method, as "dir.Type".
func declaredConfigTypes(t *testing.T) []string {
	t.Helper()

	var declared []string

	err := filepath.WalkDir(moduleRoot, func(path string, d fs.DirEntry, err error) error {
		if err != nil {
			return err
		}

		if d.IsDir() {
			switch d.Name() {
			case "testdata", "mock", "vendor", ".git":
				return filepath.SkipDir
			}

			return nil
		}

		if !strings.HasSuffix(path, ".go") || strings.HasSuffix(path, "_test.go") {
			return nil
		}

		file, parseErr := parser.ParseFile(token.NewFileSet(), path, nil, parser.SkipObjectResolution)
		if parseErr != nil {
			return parseErr
		}

		dir, relErr := filepath.Rel(moduleRoot, filepath.Dir(path))
		if relErr != nil {
			return relErr
		}

		for _, decl := range file.Decls {
			fn, ok := decl.(*ast.FuncDecl)
			if !ok || fn.Recv == nil || fn.Name.Name != "ValidateWithContext" {
				continue
			}

			declared = append(declared, filepath.ToSlash(dir)+"."+receiverName(fn.Recv.List[0].Type))
		}

		return nil
	})
	must.NoError(t, err)

	slices.Sort(declared)

	return declared
}

func receiverName(expr ast.Expr) string {
	switch typed := expr.(type) {
	case *ast.StarExpr:
		return receiverName(typed.X)
	case *ast.Ident:
		return typed.Name
	case *ast.IndexExpr:
		return receiverName(typed.X)
	default:
		return fmt.Sprintf("%T", expr)
	}
}

func TestConfigConformance(T *testing.T) {
	T.Parallel()

	for _, c := range configTypes {
		T.Run(c.name(), func(t *testing.T) {
			t.Parallel()

			typ := reflect.TypeOf(c.zero)

			t.Run("declares no default in a tag", func(t *testing.T) {
				t.Parallel()

				for _, field := range taggedDefaults(typ, nil, 0) {
					t.Errorf("%s carries an envDefault tag; put the default in WithDefaults", field)
				}
			})

			t.Run("WithDefaults is a value method returning the type", func(t *testing.T) {
				t.Parallel()

				method, declared := typ.MethodByName(withDefaultsName)
				if !declared {
					if _, onPointer := reflect.PointerTo(typ).MethodByName(withDefaultsName); onPointer {
						t.Fatalf("%s declares WithDefaults on the pointer; declare it on the value, so it cannot write to its receiver", typ)
					}

					return
				}

				must.EqOp(t, 1, method.Type.NumIn())
				must.EqOp(t, 1, method.Type.NumOut())
				test.EqOp(t, typ, method.Type.Out(0))
			})

			t.Run("defaults every sub-config that has defaults", func(t *testing.T) {
				t.Parallel()

				if c.selectiveSubDefaults != "" {
					t.Skip(c.selectiveSubDefaults)
				}

				checkSubConfigDefaults(t, typ)
			})

			t.Run("WithDefaults leaves its receiver alone", func(t *testing.T) {
				t.Parallel()

				receiver := populated(typ)
				before := populated(typ)

				if _, ok := applyWithDefaults(receiver); !ok {
					return
				}

				test.True(t, reflect.DeepEqual(before.Interface(), receiver.Interface()),
					test.Sprintf("WithDefaults wrote to its receiver:\nbefore: %+v\nafter:  %+v", before.Interface(), receiver.Interface()))
			})

			t.Run("WithDefaults is idempotent", func(t *testing.T) {
				t.Parallel()

				once, ok := applyWithDefaults(populated(typ))
				if !ok {
					return
				}

				twice, _ := applyWithDefaults(once)

				test.True(t, reflect.DeepEqual(once.Interface(), twice.Interface()))
			})

			t.Run("the zero value validates unless an operator must choose", func(t *testing.T) {
				t.Parallel()

				err := validate(t, reflect.New(typ).Elem())

				if c.operatorRequired == "" {
					test.NoError(t, err, test.Sprint("the zero value must validate: every field it leaves unset has a default"))
				} else {
					test.Error(t, err, test.Sprintf("expected the zero value to fail, because %s", c.operatorRequired))
				}
			})

			t.Run("validation does not write to the config", func(t *testing.T) {
				t.Parallel()

				cfg := populated(typ)
				_ = validate(t, cfg)

				test.True(t, reflect.DeepEqual(populated(typ).Interface(), cfg.Interface()),
					test.Sprint("ValidateWithContext wrote to the config it validated"))
			})

			t.Run("an empty environment supplies nothing", func(t *testing.T) {
				t.Parallel()

				parsed := reflect.New(typ)
				must.NoError(t, config.ApplyEnvironmentForTest(parsed.Interface(), map[string]string{}))

				test.True(t, reflect.DeepEqual(envInitialized(typ).Interface(), parsed.Elem().Interface()),
					test.Sprintf("parsing an empty environment set fields; a default may be hiding in a tag:\n%+v", parsed.Elem().Interface()))
			})

			t.Run("WithStrict knows every setting", func(t *testing.T) {
				t.Parallel()

				const prefix = "STRICT_"

				// Every nil pointer is allocated in what the settings are written
				// from, and in none of what they are checked against.
				hand := populated(typ)
				environment := map[string]string{}
				fill(hand, prefix, environment, 0)

				test.SliceEmpty(t, config.UnknownVariablesForTest(reflect.New(typ).Interface(), prefix, environment))

				revealed, err := config.RevealSecretsForTest(hand.Addr().Interface())
				must.NoError(t, err)

				for _, ct := range []encodingpkg.ContentType{
					encodingpkg.ContentTypeJSON, encodingpkg.ContentTypeTOML, encodingpkg.ContentTypeYAML,
				} {
					contents, encodeErr := encodingpkg.Encode(revealed, ct)
					must.NoError(t, encodeErr)

					unknown, keysErr := config.UnknownKeysForTest(t.Context(), contents, ct, typ)
					must.NoError(t, keysErr)
					test.SliceEmpty(t, unknown, test.Sprintf("%s:\n%s", ct, contents))
				}
			})

			t.Run("environment, file and hand-built agree", func(t *testing.T) {
				t.Parallel()

				hand := envInitialized(typ)
				environment := map[string]string{}
				fill(hand, "", environment, 0)

				fromEnv := reflect.New(typ)
				must.NoError(t, config.ApplyEnvironmentForTest(fromEnv.Interface(), environment))

				test.True(t, reflect.DeepEqual(hand.Interface(), fromEnv.Elem().Interface()),
					test.Sprintf("environment %v\nhand-built: %+v\nfrom env:   %+v", environment, hand.Interface(), fromEnv.Elem().Interface()))

				// The file is written with its secrets revealed: a file that
				// left them out would agree with nothing.
				revealed, err := config.RevealSecretsForTest(hand.Addr().Interface())
				must.NoError(t, err)

				contents, err := json.Marshal(revealed)
				must.NoError(t, err)

				fromFile := reflect.New(typ)
				must.NoError(t, config.ApplyEnvironmentForTest(fromFile.Interface(), map[string]string{}))
				must.NoError(t, json.Unmarshal(contents, fromFile.Interface()))

				test.True(t, reflect.DeepEqual(hand.Interface(), fromFile.Elem().Interface()),
					test.Sprintf("file %s\nhand-built: %+v\nfrom file:  %+v", contents, hand.Interface(), fromFile.Elem().Interface()))

				effectiveHand, ok := applyWithDefaults(hand)
				if !ok {
					return
				}

				effectiveEnv, _ := applyWithDefaults(fromEnv.Elem())
				effectiveFile, _ := applyWithDefaults(fromFile.Elem())

				test.True(t, reflect.DeepEqual(effectiveHand.Interface(), effectiveEnv.Interface()))
				test.True(t, reflect.DeepEqual(effectiveHand.Interface(), effectiveFile.Interface()))
			})
		})
	}
}

// taggedDefaults names every field reachable from typ, in this module, that
// declares an envDefault.
func taggedDefaults(typ reflect.Type, path []string, depth int) []string {
	for typ.Kind() == reflect.Pointer || typ.Kind() == reflect.Slice || typ.Kind() == reflect.Map {
		typ = typ.Elem()
	}

	if depth > maxDepth || typ.Kind() != reflect.Struct || !strings.HasPrefix(typ.PkgPath(), modulePath) {
		return nil
	}

	var found []string

	for field := range typ.Fields() {
		fieldPath := append(slices.Clone(path), field.Name)

		if _, tagged := field.Tag.Lookup("envDefault"); tagged {
			found = append(found, typ.String()+"."+strings.Join(fieldPath, "."))
		}

		found = append(found, taggedDefaults(field.Type, fieldPath, depth+1)...)
	}

	return found
}

// checkSubConfigDefaults fails when typ holds a sub-config whose WithDefaults
// changes something, and typ's own WithDefaults does not apply it.
func checkSubConfigDefaults(t *testing.T, typ reflect.Type) {
	t.Helper()

	parent := populated(typ)

	for i := range typ.NumField() {
		field := typ.Field(i)
		if !field.IsExported() {
			continue
		}

		subType := field.Type
		if subType.Kind() == reflect.Pointer {
			subType = subType.Elem()
		}

		if subType.Kind() != reflect.Struct {
			continue
		}

		subValue := parent.Field(i)
		if subValue.Kind() == reflect.Pointer {
			if subValue.IsNil() {
				continue
			}

			subValue = subValue.Elem()
		}

		wantSub, hasDefaults := applyWithDefaults(subValue)
		if !hasDefaults || reflect.DeepEqual(wantSub.Interface(), subValue.Interface()) {
			continue
		}

		defaulted, ok := applyWithDefaults(parent)
		if !ok {
			t.Errorf("%s has no WithDefaults, but its %s field has defaults it never applies", typ, field.Name)

			continue
		}

		gotSub := defaulted.Field(i)
		if gotSub.Kind() == reflect.Pointer {
			gotSub = gotSub.Elem()
		}

		test.True(t, reflect.DeepEqual(wantSub.Interface(), gotSub.Interface()),
			test.Sprintf("%s.WithDefaults does not default its %s field", typ, field.Name))
	}
}

// applyWithDefaults calls v's WithDefaults, reporting false when its type has
// none.
func applyWithDefaults(v reflect.Value) (reflect.Value, bool) {
	method := v.MethodByName(withDefaultsName)
	if !method.IsValid() {
		return v, false
	}

	return method.Call(nil)[0], true
}

// validate runs v's ValidateWithContext on a pointer to v itself, so a write
// it makes is visible to the caller.
func validate(t *testing.T, v reflect.Value) error {
	t.Helper()

	var target reflect.Value
	if v.CanAddr() {
		target = v.Addr()
	} else {
		target = reflect.New(v.Type())
		target.Elem().Set(v)
	}

	validatable, ok := target.Interface().(validation.ValidatableWithContext)
	must.True(t, ok, must.Sprintf("%s does not implement ValidatableWithContext", v.Type()))

	return validatable.ValidateWithContext(t.Context())
}

// populated returns an addressable zero value of typ with every nil pointer to
// a struct allocated, all the way down: the shape that gives WithDefaults the
// most sub-configs to default, and so the most chances to write through one.
func populated(typ reflect.Type) reflect.Value {
	v := reflect.New(typ).Elem()
	allocate(v, func(reflect.StructField) bool { return true }, 0)

	return v
}

// envInitialized returns an addressable zero value of typ with the pointers
// `env:",init"` allocates allocated, which is what parsing an empty
// environment ought to produce and nothing more.
func envInitialized(typ reflect.Type) reflect.Value {
	v := reflect.New(typ).Elem()
	allocate(v, func(field reflect.StructField) bool { return envOptions(&field)["init"] }, 0)

	return v
}

func allocate(v reflect.Value, want func(reflect.StructField) bool, depth int) {
	if depth > maxDepth || v.Kind() != reflect.Struct {
		return
	}

	for i := range v.NumField() {
		field := v.Type().Field(i)
		fieldValue := v.Field(i)

		if !field.IsExported() || field.Tag.Get("env") == "-" {
			continue
		}

		switch {
		case fieldValue.Kind() == reflect.Struct:
			allocate(fieldValue, want, depth+1)
		case fieldValue.Kind() == reflect.Pointer && field.Type.Elem().Kind() == reflect.Struct && !isLeaf(field.Type):
			if fieldValue.IsNil() {
				if !want(field) {
					continue
				}

				fieldValue.Set(reflect.New(field.Type.Elem()))
			}

			allocate(fieldValue.Elem(), want, depth+1)
		}
	}
}

// envOptions returns the options of a field's env tag: ",init", ",file" and the
// rest.
func envOptions(field *reflect.StructField) map[string]bool {
	parts := strings.Split(field.Tag.Get("env"), ",")

	options := make(map[string]bool, len(parts))
	for _, option := range parts[1:] {
		options[option] = true
	}

	return options
}

// isLeaf reports whether a struct type is parsed from one variable rather than
// walked field by field — anything that unmarshals itself from text.
func isLeaf(typ reflect.Type) bool {
	textUnmarshaler := reflect.TypeFor[encoding.TextUnmarshaler]()
	jsonUnmarshaler := reflect.TypeFor[json.Unmarshaler]()

	if typ.Kind() == reflect.Pointer {
		typ = typ.Elem()
	}

	ptr := reflect.PointerTo(typ)

	return ptr.Implements(textUnmarshaler) || ptr.Implements(jsonUnmarshaler) || typ.PkgPath() == "time"
}

// fill sets every field of v that both an environment variable and a JSON file
// can reach to a sample value, and records the variable that sets it.
func fill(v reflect.Value, envPrefix string, environment map[string]string, depth int) {
	if depth > maxDepth {
		return
	}

	for i := range v.NumField() {
		field := v.Type().Field(i)
		fieldValue := v.Field(i)

		if !field.IsExported() || jsonName(&field) == "-" {
			continue
		}

		envName, _, _ := strings.Cut(field.Tag.Get("env"), ",")
		if envName == "-" {
			continue
		}

		options := envOptions(&field)
		prefix := envPrefix + field.Tag.Get("envPrefix")

		switch {
		case fieldValue.Kind() == reflect.Struct && !isLeaf(field.Type):
			fill(fieldValue, prefix, environment, depth+1)

			continue
		case fieldValue.Kind() == reflect.Pointer && field.Type.Elem().Kind() == reflect.Struct && !isLeaf(field.Type):
			if !fieldValue.IsNil() {
				fill(fieldValue.Elem(), prefix, environment, depth+1)
			}

			continue
		}

		// A config.Duration unmarshals itself from text, which makes it a leaf,
		// but it is one setSample has a sample of: the environment and the file
		// both write it as a duration string, and that they agree is the point.
		// A map of Secrets that unmarshals itself is the same: it is still
		// spelled as any other map is.
		sampled := isDuration(field.Type) || holdsSecretElements(field.Type)
		if envName == "" || options["file"] || (isLeaf(field.Type) && !sampled) {
			continue
		}

		rendered, ok := setSample(fieldValue, &field)
		if ok {
			environment[envPrefix+envName] = rendered
		}
	}
}

func jsonName(field *reflect.StructField) string {
	name, _, _ := strings.Cut(field.Tag.Get("json"), ",")

	return name
}

// setSample sets v to a non-zero sample of its type and returns how the
// environment spells it, or false for a type with no sample here.
func setSample(v reflect.Value, field *reflect.StructField) (string, bool) {
	if v.Kind() == reflect.Pointer {
		elem := reflect.New(v.Type().Elem())

		rendered, ok := setSample(elem.Elem(), field)
		if ok {
			v.Set(elem)
		}

		return rendered, ok
	}

	if v.Type() == durationType {
		v.SetInt(int64(7 * time.Second))

		return "7s", true
	}

	switch v.Kind() {
	case reflect.String:
		v.SetString("sample")

		return "sample", true
	case reflect.Bool:
		v.SetBool(true)

		return "true", true
	case reflect.Int, reflect.Int8, reflect.Int16, reflect.Int32, reflect.Int64:
		v.SetInt(7)

		return "7", true
	case reflect.Uint, reflect.Uint8, reflect.Uint16, reflect.Uint32, reflect.Uint64:
		v.SetUint(7)

		return "7", true
	case reflect.Float32, reflect.Float64:
		v.SetFloat(1.5)

		return strconv.FormatFloat(1.5, 'f', -1, 64), true
	case reflect.Slice:
		if v.Type().Elem().Kind() != reflect.String || isLeaf(v.Type().Elem()) {
			return "", false
		}

		separator := field.Tag.Get("envSeparator")
		if separator == "" {
			separator = ","
		}

		slice := reflect.MakeSlice(v.Type(), 2, 2)
		slice.Index(0).SetString("a")
		slice.Index(1).SetString("b")
		v.Set(slice)

		return "a" + separator + "b", true
	case reflect.Map:
		if v.Type().Key().Kind() != reflect.String || v.Type().Elem().Kind() != reflect.String {
			return "", false
		}

		keyValueSeparator := field.Tag.Get("envKeyValSeparator")
		if keyValueSeparator == "" {
			keyValueSeparator = ":"
		}

		m := reflect.MakeMap(v.Type())
		m.SetMapIndex(reflect.ValueOf("k").Convert(v.Type().Key()), reflect.ValueOf("v").Convert(v.Type().Elem()))
		v.Set(m)

		return "k" + keyValueSeparator + "v", true
	default:
		return "", false
	}
}
