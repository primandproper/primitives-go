package config_test

import (
	"bytes"
	"encoding/json"
	"fmt"
	"log/slog"
	"reflect"
	"regexp"
	"slices"
	"strings"
	"testing"

	"github.com/primandproper/primitives-go/v3/config"

	"github.com/BurntSushi/toml"
	"github.com/shoenig/test"
	"github.com/shoenig/test/must"
	"go.yaml.in/yaml/v4"
)

// The tests in this file hold every config type in the module to the rule
// config.Secret exists for: a credential is a Secret, and no way of printing or
// serializing a config shows one.

// secretSentinel is what every Secret is set to, so that finding it anywhere in
// an output is the failure.
const secretSentinel = "conformance-sentinel-c4f3"

var secretType = reflect.TypeFor[config.Secret]()

// credentialWords are the words that make a field a credential by its name,
// compared against the lower-cased field name.
var credentialWords = []string{
	"password", "passwd", "secret", "token", "apikey", "privatekey", "signingkey",
	"sdkkey", "hashkey", "blockkey", "applicationkey", "accesskey", "connectionstring", "dsn",
}

// notCredentialSuffixes end the name of something about a credential rather
// than the credential itself: AccessKeyID, AuthKeyPath, TLSCertificateKeyFile.
var notCredentialSuffixes = []string{"id", "path", "file", "prefix", "name", "endpoint"}

// notCredentials are fields named like credentials that are not one, each with
// the reason. Empty is the goal.
var notCredentials = map[string]string{}

func isCredentialName(name string) bool {
	lower := strings.ToLower(name)

	for _, suffix := range notCredentialSuffixes {
		if strings.HasSuffix(lower, suffix) {
			return false
		}
	}

	for _, word := range credentialWords {
		if strings.Contains(lower, word) {
			return true
		}
	}

	return false
}

// holdsPlainString reports whether typ is a string, or a container of strings,
// that is not a Secret.
func holdsPlainString(typ reflect.Type) bool {
	for typ.Kind() == reflect.Pointer || typ.Kind() == reflect.Slice || typ.Kind() == reflect.Array || typ.Kind() == reflect.Map {
		typ = typ.Elem()
	}

	return typ.Kind() == reflect.String && typ != secretType
}

func TestConfigConformance_Secrets(T *testing.T) {
	T.Parallel()

	for _, c := range configTypes {
		T.Run(c.name(), func(t *testing.T) {
			t.Parallel()

			typ := reflect.TypeOf(c.zero)

			t.Run("every credential is a Secret", func(t *testing.T) {
				t.Parallel()

				walkFields(typ, func(owner reflect.Type, field *reflect.StructField) {
					name := owner.String() + "." + field.Name
					if !isCredentialName(field.Name) || !holdsPlainString(field.Type) {
						return
					}

					if reason, exempt := notCredentials[name]; exempt {
						t.Logf("%s is exempt: %s", name, reason)

						return
					}

					t.Errorf("%s is named like a credential but is a %s; make it a config.Secret", name, field.Type)
				})
			})

			t.Run("every Secret is tagged to be left out of JSON and YAML", func(t *testing.T) {
				t.Parallel()

				walkFields(typ, func(owner reflect.Type, field *reflect.StructField) {
					name := owner.String() + "." + field.Name

					jsonOption := "omitzero"
					switch {
					case field.Type == secretType:
					case holdsSecretElements(field.Type):
						// A slice's or map's IsZero is its own, not its elements', so
						// omitempty leaves out the empty one and that is all
						// either option can do.
						jsonOption = "omitempty"
					default:
						return
					}

					jsonName, jsonOptions, _ := strings.Cut(field.Tag.Get("json"), ",")
					yamlName, yamlOptions, _ := strings.Cut(field.Tag.Get("yaml"), ",")

					test.True(t, jsonName != "" && jsonName != "-" && slices.Contains(strings.Split(jsonOptions, ","), jsonOption),
						test.Sprintf("%s: a Secret's json tag names it and carries %s, so a file can set it and a dump leaves it out; got %q", name, jsonOption, field.Tag.Get("json")))
					test.True(t, yamlName != "" && yamlName != "-" && slices.Contains(strings.Split(yamlOptions, ","), "omitempty"),
						test.Sprintf("%s: a Secret's yaml tag names it and carries omitempty; got %q", name, field.Tag.Get("yaml")))
				})
			})

			t.Run("no output shows a Secret", func(t *testing.T) {
				t.Parallel()

				cfg := populated(typ)
				if setSecrets(cfg, 0) == 0 {
					return
				}

				outputs := map[string]string{}

				jsonOut, err := json.Marshal(cfg.Interface())
				must.NoError(t, err)
				outputs["json"] = string(jsonOut)

				yamlOut, err := yaml.Marshal(cfg.Interface())
				must.NoError(t, err)
				outputs["yaml"] = string(yamlOut)

				var tomlOut bytes.Buffer
				must.NoError(t, toml.NewEncoder(&tomlOut).Encode(cfg.Interface()))
				outputs["toml"] = tomlOut.String()

				// Not %s or %d: a config holding a pointer to a sub-config
				// is a wrong verb for the pointer, and fmt prints what it
				// points at with every method switched off. See Secret.
				for _, format := range []string{"%v", "%+v", "%#v"} {
					outputs[format] = fmt.Sprintf(format, cfg.Interface())
					outputs["pointer "+format] = fmt.Sprintf(format, cfg.Addr().Interface())
				}

				var logged bytes.Buffer
				slog.New(slog.NewTextHandler(&logged, nil)).Info("config", "config", cfg.Interface())
				slog.New(slog.NewJSONHandler(&logged, nil)).Info("config", "config", cfg.Interface())
				outputs["slog"] = logged.String()

				for name, out := range outputs {
					test.StrNotContains(t, out, secretSentinel, test.Sprintf("%s shows a secret:\n%s", name, out))
				}

				// JSON and YAML leave the key out too, not only the value.
				for _, key := range secretKeys(typ, "json") {
					test.StrNotContains(t, outputs["json"], `"`+key+`":`, test.Sprintf("json keeps the %s key:\n%s", key, outputs["json"]))
				}

				for _, key := range secretKeys(typ, "yaml") {
					test.False(t, regexp.MustCompile(`(?m)^\s*`+regexp.QuoteMeta(key)+`:`).MatchString(outputs["yaml"]),
						test.Sprintf("yaml keeps the %s key:\n%s", key, outputs["yaml"]))
				}
			})

			t.Run("a rendered file can carry every Secret, and loads it back", func(t *testing.T) {
				t.Parallel()

				cfg := populated(typ)
				if setSecrets(cfg, 0) == 0 {
					return
				}

				revealed, err := config.RevealSecretsForTest(cfg.Addr().Interface())
				must.NoError(t, err)

				contents, err := json.Marshal(revealed)
				must.NoError(t, err)

				loaded := reflect.New(typ)
				must.NoError(t, json.Unmarshal(contents, loaded.Interface()))

				test.True(t, reflect.DeepEqual(cfg.Interface(), loaded.Elem().Interface()),
					test.Sprintf("rendered %s\nwant: %+v\ngot:  %+v", contents, cfg.Interface(), loaded.Elem().Interface()))

				omitted, err := config.OmitSecretsForTest(cfg.Addr().Interface())
				must.NoError(t, err)

				contents, err = json.Marshal(omitted)
				must.NoError(t, err)
				test.StrNotContains(t, string(contents), secretSentinel)
			})
		})
	}
}

func holdsSecretElements(typ reflect.Type) bool {
	switch typ.Kind() {
	case reflect.Slice, reflect.Array, reflect.Map:
		return typ.Elem() == secretType
	default:
		return false
	}
}

// walkFields calls visit for every exported field reachable from typ through
// struct types of this module.
func walkFields(typ reflect.Type, visit func(owner reflect.Type, field *reflect.StructField)) {
	walkFieldsDepth(typ, visit, 0)
}

func walkFieldsDepth(typ reflect.Type, visit func(owner reflect.Type, field *reflect.StructField), depth int) {
	for typ.Kind() == reflect.Pointer || typ.Kind() == reflect.Slice || typ.Kind() == reflect.Map {
		typ = typ.Elem()
	}

	if depth > maxDepth || typ.Kind() != reflect.Struct || !strings.HasPrefix(typ.PkgPath(), modulePath) {
		return
	}

	for field := range typ.Fields() {
		if !field.IsExported() {
			continue
		}

		visit(typ, &field)
		walkFieldsDepth(field.Type, visit, depth+1)
	}
}

// secretKeys returns the key every Secret field reachable from typ is written
// under in format, by its tag. A slice or map of them is not among them: its
// elements are written empty, and only an empty one is left out.
func secretKeys(typ reflect.Type, format string) []string {
	var keys []string

	walkFields(typ, func(_ reflect.Type, field *reflect.StructField) {
		if field.Type != secretType {
			return
		}

		if name, _, _ := strings.Cut(field.Tag.Get(format), ","); name != "" && name != "-" {
			keys = append(keys, name)
		}
	})

	return keys
}

// setSecrets sets every Secret reachable from v through structs and allocated
// pointers to secretSentinel, and returns how many it set.
func setSecrets(v reflect.Value, depth int) int {
	if depth > maxDepth || v.Kind() != reflect.Struct {
		return 0
	}

	set := 0

	for i := range v.NumField() {
		field := v.Type().Field(i)
		value := v.Field(i)

		if !field.IsExported() {
			continue
		}

		switch {
		case field.Type == secretType:
			value.SetString(secretSentinel)
			set++
		case holdsSecretElements(field.Type) && field.Type.Kind() == reflect.Slice:
			value.Set(reflect.ValueOf([]config.Secret{secretSentinel}).Convert(field.Type))
			set++
		case holdsSecretElements(field.Type) && field.Type.Kind() == reflect.Map:
			value.Set(reflect.ValueOf(map[string]config.Secret{"k1": secretSentinel}).Convert(field.Type))
			set++
		case value.Kind() == reflect.Struct:
			set += setSecrets(value, depth+1)
		case value.Kind() == reflect.Pointer && !value.IsNil():
			set += setSecrets(value.Elem(), depth+1)
		}
	}

	return set
}

func TestIsCredentialName(t *testing.T) {
	t.Parallel()

	for _, name := range []string{
		"Password", "APIKey", "SecretAccessKey", "Base64EncodedSigningKey", "SDKKey", "ConnectionString",
		"AuthToken", "WebhookSecret", "AdditionalSecrets", "PrivateAPIKey", "Base64EncodedHashKey", "ApplicationKey",
	} {
		test.True(t, isCredentialName(name), test.Sprint(name))
	}

	for _, name := range []string{
		"AccessKeyID", "ApplicationKeyID", "AuthKeyPath", "TLSCertificateKeyFile", "KeyPrefix", "Username", "Key", "CredentialsPath",
	} {
		test.False(t, isCredentialName(name), test.Sprint(name))
	}

	test.True(t, holdsPlainString(reflect.TypeFor[string]()))
	test.True(t, holdsPlainString(reflect.TypeFor[[]string]()))
	test.True(t, holdsPlainString(reflect.TypeFor[*string]()))
	test.False(t, holdsPlainString(reflect.TypeFor[config.Secret]()))
	test.False(t, holdsPlainString(reflect.TypeFor[[]config.Secret]()))
}
