package tokenscfg

import (
	"encoding/base64"
	"os"
	"path/filepath"
	"testing"
	"time"

	"github.com/primandproper/primitives-go/v3/authentication/tokens"
	"github.com/primandproper/primitives-go/v3/config"
	platformerrors "github.com/primandproper/primitives-go/v3/errors"

	"github.com/samber/do/v2"
	"github.com/shoenig/test"
	"github.com/shoenig/test/must"
)

// twoKeys is the keyset the tests configure.
func twoKeys() tokens.Keyset { return exampleKeyset() }

// configuredKeys is twoKeys as a KeysConfig.
func configuredKeys() *KeysConfig {
	cfg := &KeysConfig{Keys: map[string]config.Secret{}}
	for id, material := range twoKeys() {
		cfg.Keys[string(id)] = config.Secret(base64.StdEncoding.EncodeToString(material))
	}

	return cfg
}

// loadKeys writes contents to a file named name and loads it, by its extension.
func loadKeys(t *testing.T, name, contents string) *KeysConfig {
	t.Helper()

	path := filepath.Join(t.TempDir(), name)
	must.NoError(t, os.WriteFile(path, []byte(contents), 0o600))

	load := map[string]func() (*KeysConfig, error){
		".json": func() (*KeysConfig, error) { return config.LoadFromJSONFile[KeysConfig](t.Context(), path) },
		".yaml": func() (*KeysConfig, error) { return config.LoadFromYAMLFile[KeysConfig](t.Context(), path) },
		".toml": func() (*KeysConfig, error) { return config.LoadFromTOMLFile[KeysConfig](t.Context(), path) },
	}[filepath.Ext(name)]

	cfg, err := load()
	must.NoError(t, err)

	return cfg
}

func TestKeysConfig_LoadsAlike(T *testing.T) {
	T.Parallel()

	keys := configuredKeys().Keys
	k1, k2 := keys["k1"].Reveal(), keys["k2"].Reveal()

	for name, contents := range map[string]string{
		"keys.json": `{"keys":{"k1":"` + k1 + `","k2":"` + k2 + `"}}`,
		"keys.yaml": "keys:\n  k1: " + k1 + "\n  k2: " + k2 + "\n",
		"keys.toml": "[keys]\nk1 = \"" + k1 + "\"\nk2 = \"" + k2 + "\"\n",
	} {
		T.Run(name, func(t *testing.T) {
			t.Parallel()

			cfg := loadKeys(t, name, contents)
			must.NoError(t, cfg.ValidateWithContext(t.Context()))

			keyset, err := cfg.Keyset()
			must.NoError(t, err)
			test.Eq(t, twoKeys(), keyset)
		})
	}
}

func TestKeysConfig_LoadsFromEnvironment(t *testing.T) {
	keys := configuredKeys().Keys
	t.Setenv("KEYS", "k1:"+keys["k1"].Reveal()+",k2:"+keys["k2"].Reveal())

	// The environment's keys replace the file's.
	keyset, err := loadKeys(t, "keys.json", `{"keys":{"k0":"AAAA"}}`).Keyset()
	must.NoError(t, err)
	test.Eq(t, twoKeys(), keyset)
}

func TestKeysConfig_EnvironmentErrorShowsNoKey(t *testing.T) {
	t.Setenv("KEYS", "hunter2hunter2")

	err := config.ApplyEnvironmentVariables(&KeysConfig{})
	must.Error(t, err)
	test.StrNotContains(t, err.Error(), "hunter2")
}

func TestKeysConfig_Renders(T *testing.T) {
	T.Parallel()

	type renderer func(t *testing.T, path string, opts ...config.RenderOption) error

	envs := func(path string) []config.Environment[KeysConfig] {
		return []config.Environment[KeysConfig]{{Name: "test", Path: path, Config: configuredKeys()}}
	}

	for name, render := range map[string]renderer{
		"keys.json": func(t *testing.T, path string, opts ...config.RenderOption) error {
			t.Helper()
			return config.RenderJSONFiles(t.Context(), envs(path), opts...)
		},
		"keys.yaml": func(t *testing.T, path string, opts ...config.RenderOption) error {
			t.Helper()
			return config.RenderYAMLFiles(t.Context(), envs(path), opts...)
		},
		"keys.toml": func(t *testing.T, path string, opts ...config.RenderOption) error {
			t.Helper()
			return config.RenderTOMLFiles(t.Context(), envs(path), opts...)
		},
	} {
		T.Run(name+" leaves every key out", func(t *testing.T) {
			t.Parallel()

			path := filepath.Join(t.TempDir(), name)
			must.NoError(t, render(t, path))

			contents, err := os.ReadFile(path)
			must.NoError(t, err)
			test.StrNotContains(t, string(contents), "keys")

			for id, key := range configuredKeys().Keys {
				test.StrNotContains(t, string(contents), id)
				test.StrNotContains(t, string(contents), key.Reveal())
			}
		})

		T.Run(name+" round-trips revealed keys", func(t *testing.T) {
			t.Parallel()

			path := filepath.Join(t.TempDir(), name)
			must.NoError(t, render(t, path, config.WithSecretsRevealed()))

			contents, err := os.ReadFile(path)
			must.NoError(t, err)

			keyset, err := loadKeys(t, name, string(contents)).Keyset()
			must.NoError(t, err)
			test.Eq(t, twoKeys(), keyset)
		})
	}
}

func TestKeysConfig_Keyset(T *testing.T) {
	T.Parallel()

	T.Run("reads either alphabet, padded or not", func(t *testing.T) {
		t.Parallel()

		// Every sextet is the last in the alphabet, "/" or "_".
		material := make([]byte, 32)
		for i := range material {
			material[i] = 0xff
		}

		for _, encoding := range []*base64.Encoding{
			base64.StdEncoding, base64.RawStdEncoding, base64.URLEncoding, base64.RawURLEncoding,
		} {
			cfg := &KeysConfig{Keys: map[string]config.Secret{"k1": config.Secret(encoding.EncodeToString(material))}}

			keyset, err := cfg.Keyset()
			must.NoError(t, err)
			test.Eq(t, tokens.Keyset{"k1": material}, keyset)
		}
	})

	T.Run("nil config", func(t *testing.T) {
		t.Parallel()

		var cfg *KeysConfig

		_, err := cfg.Keyset()
		test.ErrorIs(t, err, platformerrors.ErrNilInputParameter)
	})

	T.Run("no keys", func(t *testing.T) {
		t.Parallel()

		_, err := (&KeysConfig{}).Keyset()
		test.ErrorIs(t, err, platformerrors.ErrEmptyInputProvided)
	})

	for name, value := range map[string]config.Secret{"empty": "", "not base64": "hunter2!"} {
		T.Run("names a key that is "+name, func(t *testing.T) {
			t.Parallel()

			cfg := configuredKeys()
			cfg.Keys["k2"] = value

			_, err := cfg.Keyset()
			must.ErrorContains(t, err, `"k2"`)
			test.StrNotContains(t, err.Error(), "hunter2")
			test.Error(t, cfg.ValidateWithContext(t.Context()))
		})
	}
}

// rotationStep is a deployment's whole configuration at one step of a rotation.
type rotationStep struct {
	Keys   KeysConfig `json:"keyset"`
	Tokens Config     `json:"tokens"`
}

func TestKeysConfig_RotatesByConfigAlone(T *testing.T) {
	T.Parallel()

	keys := configuredKeys().Keys
	k1, k2 := `"k1":"`+keys["k1"].Reveal()+`"`, `"k2":"`+keys["k2"].Reveal()+`"`

	for _, provider := range []string{ProviderJWT, ProviderPASETO} {
		T.Run(provider, func(t *testing.T) {
			t.Parallel()

			build := func(keys, current string) tokens.IssuerVerifier {
				path := filepath.Join(t.TempDir(), "config.json")
				must.NoError(t, os.WriteFile(path, []byte(`{"keyset":{"keys":{`+keys+`}},"tokens":{"provider":"`+provider+
					`","issuer":"issuer","audience":"audience","currentKeyID":"`+current+`"}}`), 0o600))

				step, err := config.LoadFromJSONFile[rotationStep](t.Context(), path)
				must.NoError(t, err)

				keyset, err := step.Keys.Keyset()
				must.NoError(t, err)

				issuer, err := NewTokenIssuer(t.Context(), &step.Tokens, keyset)
				must.NoError(t, err)

				return issuer
			}

			token, _, err := build(k1, "k1").IssueToken(t.Context(), "subject", time.Minute, nil)
			must.NoError(t, err)

			claims, err := build(k1+","+k2, "k2").ParseToken(t.Context(), token)
			must.NoError(t, err)
			test.EqOp(t, "subject", claims.Subject())
		})
	}
}

func TestRegisterKeyset(T *testing.T) {
	T.Parallel()

	T.Run("supplies RegisterTokenIssuer", func(t *testing.T) {
		t.Parallel()

		i := do.New()
		do.ProvideValue(i, t.Context())
		do.ProvideValue(i, configuredKeys())
		do.ProvideValue(i, &Config{Provider: ProviderJWT, Issuer: "issuer", Audience: "audience", CurrentKeyID: "k1"})

		RegisterKeyset(i)
		RegisterTokenIssuer(i)

		issuer, err := do.Invoke[tokens.IssuerVerifier](i)
		must.NoError(t, err)

		token, _, err := issuer.IssueToken(t.Context(), "subject", time.Minute, nil)
		must.NoError(t, err)

		claims, err := issuer.ParseToken(t.Context(), token)
		must.NoError(t, err)
		test.EqOp(t, "subject", claims.Subject())
	})

	T.Run("surfaces a config with no keys", func(t *testing.T) {
		t.Parallel()

		i := do.New()
		do.ProvideValue(i, &KeysConfig{})

		RegisterKeyset(i)

		_, err := do.Invoke[tokens.Keyset](i)
		test.ErrorIs(t, err, platformerrors.ErrEmptyInputProvided)
	})
}
