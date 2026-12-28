package config

import (
	"bytes"
	"context"
	"encoding/json"
	"os"
	"path/filepath"
	"reflect"
	"strings"
	"testing"
	"time"

	"github.com/primandproper/primitives-go/v3/encoding"

	"github.com/BurntSushi/toml"
	"github.com/shoenig/test"
	"github.com/shoenig/test/must"
	"go.yaml.in/yaml/v4"
)

type strictTokens struct {
	Issuer string   `env:"ISSUER" json:"issuer" toml:"issuer" yaml:"issuer"`
	TTL    Duration `env:"TTL"    json:"ttl"    toml:"ttl"    yaml:"ttl"`
}

type strictTenant struct {
	Name string `env:"NAME" json:"name" toml:"name" yaml:"name"`
}

type strictConfig struct {
	Tokens  *strictTokens           `envPrefix:"TOKENS_" json:"tokens"  toml:"tokens"  yaml:"tokens"`
	Extra   map[string]any          `json:"extra"        toml:"extra"   yaml:"extra"`
	Regions map[string]strictTenant `json:"regions"      toml:"regions" yaml:"regions"`
	Outer   struct {
		Inner struct {
			Tokens strictTokens `envPrefix:"TOKENS_" json:"tokens" toml:"tokens" yaml:"tokens"`
		} `envPrefix:"INNER_" json:"inner" toml:"inner" yaml:"inner"`
	} `envPrefix:"OUTER_"  json:"outer"   toml:"outer"   yaml:"outer"`
	Name    string         `env:"NAME"          json:"name"    toml:"name"    yaml:"name"`
	Tenants []strictTenant `envPrefix:"TENANTS" json:"tenants" toml:"tenants" yaml:"tenants"`
}

const unknownValue = "hunter2"

// strictFormats is one config with two unknown keys, one of them nested, in each
// format, and with keys under a map and an any that only look unknown.
var strictFormats = []struct {
	load     func(ctx context.Context, path string, opts ...Option) (*strictConfig, error)
	name     string
	contents string
}{
	{
		name: "JSON",
		load: LoadFromJSONFile[strictConfig],
		contents: `{"name": "a", "disableSSL": "hunter2", "extra": {"any": {"thing": [{"x": 1}]}},
			"tenants": [{"name": "t"}, {"label": "hunter2"}], "regions": {"eu": {"name": "r"}}}`,
	},
	{
		name: "YAML",
		load: LoadFromYAMLFile[strictConfig],
		contents: `
name: a
disableSSL: hunter2
extra: {any: {thing: [{x: 1}]}}
tenants: [{name: t}, {label: hunter2}]
regions: {eu: {name: r}}
`,
	},
	{
		name: "TOML",
		load: LoadFromTOMLFile[strictConfig],
		contents: `
name = "a"
disableSSL = "hunter2"
[extra.any]
thing = [{x = 1}]
[[tenants]]
name = "t"
[[tenants]]
label = "hunter2"
[regions.eu]
name = "r"
`,
	},
}

func writeStrictFile(t *testing.T, contents string) string {
	t.Helper()

	path := filepath.Join(t.TempDir(), "config")
	must.NoError(t, os.WriteFile(path, []byte(contents), 0o600))

	return path
}

func TestWithStrict_Files(T *testing.T) {
	T.Parallel()

	for _, format := range strictFormats {
		T.Run(format.name, func(t *testing.T) {
			t.Parallel()

			path := writeStrictFile(t, format.contents)

			cfg, err := format.load(t.Context(), path, WithStrict())
			must.Error(t, err)
			test.Nil(t, cfg)
			test.StrContains(t, err.Error(), `file keys "disableSSL", "tenants.1.label"`)
			test.StrNotContains(t, err.Error(), unknownValue)
			test.StrNotContains(t, err.Error(), "extra")
			test.StrNotContains(t, err.Error(), "regions")

			cfg, err = format.load(t.Context(), path)
			must.NoError(t, err)
			test.EqOp(t, "a", cfg.Name)
			test.SliceLen(t, 2, cfg.Tenants)

			known := strings.NewReplacer("disableSSL", "name2", "label", "name").Replace(format.contents)
			_, err = format.load(t.Context(), writeStrictFile(t, known), WithStrict())
			must.Error(t, err)
			test.StrContains(t, err.Error(), `file keys "name2"`)
			test.StrNotContains(t, err.Error(), "tenants")
		})
	}

	T.Run("a YAML file with more than one document", func(t *testing.T) {
		t.Parallel()

		for name, contents := range map[string]string{
			"with settings in the second": "name: a\n---\ndisableSSL: hunter2\ntokens: {issuer: hunter2}\n",
			"with an empty first":         "---\n# nothing\n---\nname: hunter2\n",
			"with an empty second":        "name: a\n---\n",
		} {
			t.Run(name, func(t *testing.T) {
				t.Parallel()

				path := writeStrictFile(t, contents)

				cfg, err := LoadFromYAMLFile[strictConfig](t.Context(), path, WithStrict())
				must.Error(t, err)
				test.Nil(t, cfg)
				test.StrContains(t, err.Error(), "more than one YAML document")
				test.StrNotContains(t, err.Error(), unknownValue)

				_, err = LoadFromYAMLFile[strictConfig](t.Context(), path)
				test.NoError(t, err)
			})
		}

		// The first document decodes, so nothing else would mention this.
		_, err := LoadFromYAMLFile[strictConfig](t.Context(), writeStrictFile(t, "name: a\n---\n{"), WithStrict())
		test.Error(t, err)
	})

	T.Run("a YAML file with one document and its markers", func(t *testing.T) {
		t.Parallel()

		cfg, err := LoadFromYAMLFile[strictConfig](t.Context(), writeStrictFile(t, "# config\n---\nname: a\n...\n# end\n"), WithStrict())
		must.NoError(t, err)
		test.EqOp(t, "a", cfg.Name)
	})

	T.Run("a file that does not decode is reported as that", func(t *testing.T) {
		t.Parallel()

		_, err := LoadFromJSONFile[strictConfig](t.Context(), writeStrictFile(t, `{"typo": 1, "tokens": {"ttl": 5}}`), WithStrict())
		must.Error(t, err)
		test.StrContains(t, err.Error(), "write a Go duration string")
	})
}

func TestWithStrict_Environment(t *testing.T) {
	t.Setenv("APP_TOKNES_ISSUER", unknownValue)
	t.Setenv("APP_CONFIG_FILEPATH", "/etc/app")
	t.Setenv("APP_EMPTY_TYPO", "")
	t.Setenv("OTHER_THING", "x")
	t.Setenv("APP_TOKENS_ISSUER", "me")
	t.Setenv("APP_OUTER_INNER_TOKENS_TTL", "1m")

	strict := []Option{WithPrefix("APP_"), WithStrict("APP_CONFIG_FILEPATH")}
	want := `environment variables "APP_EMPTY_TYPO", "APP_TOKNES_ISSUER"`

	check := func(t *testing.T, err error) {
		t.Helper()

		must.Error(t, err)
		test.StrHasSuffix(t, want, err.Error())
		test.StrNotContains(t, err.Error(), unknownValue)
	}

	t.Run("ApplyEnvironmentVariables", func(t *testing.T) { //nolint:paralleltest // shares process env with sibling subtests.
		var cfg strictConfig
		check(t, ApplyEnvironmentVariables(&cfg, strict...))
		test.EqOp(t, time.Duration(0), cfg.Outer.Inner.Tokens.TTL.Duration())

		must.NoError(t, ApplyEnvironmentVariables(&cfg, WithPrefix("APP_")))
		test.EqOp(t, time.Minute, cfg.Outer.Inner.Tokens.TTL.Duration())
	})

	t.Run("LoadFromEnvironment", func(t *testing.T) { //nolint:paralleltest // shares process env with sibling subtests.
		_, err := LoadFromEnvironment[strictConfig](strict...)
		check(t, err)

		_, err = LoadFromEnvironment[strictConfig](append(strict, WithStrict("APP_TOKNES_ISSUER", "APP_EMPTY_TYPO"))...)
		test.NoError(t, err)

		// With no prefix there is no telling whose the variables are.
		_, err = LoadFromEnvironment[strictConfig](WithStrict())
		test.NoError(t, err)
	})

	t.Run("a .env file is held to the prefix too", func(t *testing.T) { //nolint:paralleltest // shares process env with sibling subtests.
		path := writeDotEnvFile(t, "APP_DOTENV_TYPO=hunter2\nUNPREFIXED=1\nAPP_NAME=a\n")

		_, err := LoadFromDotEnvFile[strictConfig](path, strict...)
		must.Error(t, err)
		test.StrHasSuffix(t, `variables "APP_DOTENV_TYPO", "APP_EMPTY_TYPO", "APP_TOKNES_ISSUER"`, err.Error())
		test.StrNotContains(t, err.Error(), unknownValue)

		cfg, err := LoadFromDotEnvFile[strictConfig](path, WithPrefix("APP_"))
		must.NoError(t, err)
		test.EqOp(t, "a", cfg.Name)
	})

	t.Run("a file's keys and the variables are in one error", func(t *testing.T) { //nolint:paralleltest // shares process env with sibling subtests.
		_, err := LoadFromJSONFile[strictConfig](t.Context(), writeStrictFile(t, `{"typo": 1}`), strict...)
		check(t, err)
		test.StrContains(t, err.Error(), `file keys "typo"; `)
	})

	t.Run("a misspelled variable is named before the required one it leaves unset", func(t *testing.T) { //nolint:paralleltest // shares process env with sibling subtests.
		type requiredConfig struct {
			Region string `env:"REGION,required"`
		}

		_, err := LoadFromEnvironment[requiredConfig](strict...)
		must.Error(t, err)
		test.StrContains(t, err.Error(), "APP_TOKNES_ISSUER")
	})
}

type strictTree struct {
	Child *strictTree `envPrefix:"CHILD_"`
	Same  *strictTree
	Name  string `env:"NAME"`
}

func TestUnknownVariables(T *testing.T) {
	T.Parallel()

	type named struct {
		Name string `env:"NAME"`
	}

	type embedded struct {
		Zone string `env:"ZONE"`
	}

	type Embedded struct {
		Region string `env:"REGION"`
	}

	type shapes struct {
		Ignored   named  `env:"-" envPrefix:"IGNORED_"`
		NilIgnore *named `env:"-" envPrefix:"NILIGNORE_"`
		Pointers  *[]named
		File      *string `env:"FILE,file"`
		embedded
		Embedded
		private string  `env:"PRIVATE"`
		List    []named `envPrefix:"LIST"`
	}

	unknown := func(cfg any, names ...string) []string {
		environment := map[string]string{}
		for _, name := range names {
			environment["P_"+name] = "x"
		}

		return unknownVariables(cfg, newOptions(WithPrefix("P_"), WithStrict()), environment)
	}

	T.Run("agrees with the parser on which fields it reads", func(t *testing.T) {
		t.Parallel()

		cfg := &shapes{private: "", embedded: embedded{}}

		test.SliceEmpty(t, unknown(cfg, "FILE", "REGION", "LIST_0_NAME", "LIST_1_NAME", "0_NAME"))
		test.SliceContainsAll(t, []string{"P_IGNORED_NAME", "P_NILIGNORE_NAME", "P_PRIVATE", "P_ZONE", "P_LIST_00_NAME", "P_LIST_NAME", "P_LIST_X_NAME"},
			unknown(cfg, "IGNORED_NAME", "NILIGNORE_NAME", "PRIVATE", "ZONE", "LIST_00_NAME", "LIST_NAME", "LIST_X_NAME"))
	})

	T.Run("an element after a gap is not read, unless the slice is that long", func(t *testing.T) {
		t.Parallel()

		test.Eq(t, []string{"P_LIST_2_NAME"}, unknown(&shapes{}, "LIST_0_NAME", "LIST_2_NAME"))
		test.SliceEmpty(t, unknown(&shapes{List: make([]named, 3)}, "LIST_2_NAME"))
	})

	T.Run("a type that refers to itself is known at any depth", func(t *testing.T) {
		t.Parallel()

		test.Eq(t, []string{"P_CHILD_CHILD_TYPO"}, unknown(&strictTree{}, "NAME", "CHILD_CHILD_CHILD_NAME", "CHILD_CHILD_TYPO"))
	})
}

type strictEmbedded struct {
	Shared   string `json:"shared"   toml:"shared"`
	Promoted string `json:"promoted" toml:"promoted"`
}

type strictOther struct {
	Shared string `json:"shared" toml:"shared"`
}

type strictSelfDecoding struct{}

func (*strictSelfDecoding) UnmarshalJSON([]byte) error     { return nil }
func (*strictSelfDecoding) UnmarshalTOML(any) error        { return nil }
func (*strictSelfDecoding) UnmarshalYAML(*yaml.Node) error { return nil }

// TestUnknownKeys_AgreesWithDecoder holds the walk to the decoder's own idea of
// what is unknown, for the ways a field can be named that are easy to get wrong.
func TestUnknownKeys_AgreesWithDecoder(T *testing.T) {
	T.Parallel()

	type shapes struct {
		strictEmbedded
		*strictOther
		Tagged  strictTenant       `json:"tagged" toml:"tagged"`
		Self    strictSelfDecoding `json:"self"   toml:"self"`
		Skipped string             `json:"-"      toml:"-"`
		private string
		Plain   *strictTenant `json:",omitempty" toml:",omitempty"`
		Quoted  string        `json:"a b"        toml:"a b"`
	}

	_ = shapes{private: ""}

	for _, key := range []string{
		"shared", "promoted", "PROMOTED", "strictEmbedded", "tagged", "Tagged", "self", "skipped", "Skipped",
		"-", "private", "plain", "Plain", "Quoted", "a b", "A B",
	} {
		T.Run("JSON "+key, func(t *testing.T) {
			t.Parallel()

			contents, err := json.Marshal(map[string]any{key: nil})
			must.NoError(t, err)

			dec := json.NewDecoder(bytes.NewReader(contents))
			dec.DisallowUnknownFields()
			refused := dec.Decode(&shapes{}) != nil

			unknown, err := unknownKeys(t.Context(), contents, encoding.ContentTypeJSON, reflect.TypeFor[shapes]())
			must.NoError(t, err)
			test.EqOp(t, refused, len(unknown) == 1)

			_, found := findField(promotedFields(reflect.TypeFor[shapes](), "json", 0, nil), key)
			test.EqOp(t, refused, !found)
		})

		T.Run("TOML "+key, func(t *testing.T) {
			t.Parallel()

			// An empty array is the nearest TOML has to a value that says nothing.
			contents := `"` + key + `" = []`
			meta, _ := toml.Decode(contents, &shapes{})

			unknown, err := unknownKeys(t.Context(), []byte(contents), encoding.ContentTypeTOML, reflect.TypeFor[shapes]())
			must.NoError(t, err)
			test.EqOp(t, len(meta.Undecoded()) == 1, len(unknown) == 1)
		})
	}
}

func TestUnknownKeys(T *testing.T) {
	T.Parallel()

	unknown := func(t *testing.T, ct encoding.ContentType, contents string, cfg any) []string {
		t.Helper()

		must.NoError(t, encoding.NewClientEncoder(ct).Unmarshal(t.Context(), []byte(contents), cfg))

		found, err := unknownKeys(t.Context(), []byte(contents), ct, reflect.TypeOf(cfg))
		must.NoError(t, err)

		return found
	}

	T.Run("JSON looks at every occurrence of a repeated key", func(t *testing.T) {
		t.Parallel()

		test.Eq(t, []string{"tokens.typo"},
			unknown(t, encoding.ContentTypeJSON, `{"tokens": {"typo": 1}, "tokens": {"issuer": "x"}}`, &strictConfig{}))
	})

	T.Run("a type that decodes itself is left to it", func(t *testing.T) {
		t.Parallel()

		type selfConfig struct {
			Self strictSelfDecoding         `json:"self" toml:"self" yaml:"self"`
			Node yaml.Node                  `json:"-"    toml:"-"    yaml:"node"`
			Many map[string]json.RawMessage `json:"many" toml:"-"    yaml:"-"`
			Raw  json.RawMessage            `json:"raw"  toml:"-"    yaml:"-"`
		}

		test.SliceEmpty(t, unknown(t, encoding.ContentTypeJSON, `{"self": {"a": 1}, "raw": {"b": 1}, "many": {"c": {"d": 1}}}`, &selfConfig{}))
		test.SliceEmpty(t, unknown(t, encoding.ContentTypeTOML, "[self]\na = 1", &selfConfig{}))
		test.SliceEmpty(t, unknown(t, encoding.ContentTypeYAML, "self: {a: 1}\nnode: {b: 1}", &selfConfig{}))
	})

	T.Run("YAML aliases and merged mappings", func(t *testing.T) {
		t.Parallel()

		contents := `
tokens: &tokens {issuer: x, typo: 1}
outer:
  inner:
    tokens:
      <<: *tokens
      ttl: 5m
regions:
  eu: &eu {name: a}
  us: *eu
  ap: {<<: [*eu, {label: b}]}
`
		found := unknown(t, encoding.ContentTypeYAML, contents, &strictConfig{})
		test.SliceContainsAll(t, []string{"tokens.typo", "outer.inner.tokens.typo", "regions.ap.label"}, found)
	})

	T.Run("YAML inlined fields", func(t *testing.T) {
		t.Parallel()

		type closed struct {
			strictTenant `yaml:",inline"`
			Zone         string
		}

		type open struct {
			Rest   map[string]strictTenant `yaml:",inline"`
			Nested *closed                 `yaml:",inline"`
		}

		test.Eq(t, []string{"Zone"}, unknown(t, encoding.ContentTypeYAML, "name: a\nzone: b\nZone: c", &closed{}))
		test.Eq(t, []string{"other.typo"}, unknown(t, encoding.ContentTypeYAML, "name: a\nzone: b\nother: {name: c, typo: d}", &open{}))
	})

	T.Run("an empty file has no keys", func(t *testing.T) {
		t.Parallel()

		test.SliceEmpty(t, unknown(t, encoding.ContentTypeYAML, "", &strictConfig{}))
		test.SliceEmpty(t, unknown(t, encoding.ContentTypeTOML, "", &strictConfig{}))
		test.SliceEmpty(t, unknown(t, encoding.ContentTypeJSON, "null", &strictConfig{}))
	})
}
