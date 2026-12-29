package cookiescfg

import (
	"crypto/sha256"
	"encoding/base64"
	"os"
	"path/filepath"
	"testing"
	"time"

	"github.com/primandproper/primitives-go/v3/config"
	"github.com/primandproper/primitives-go/v3/cookies"
	"github.com/primandproper/primitives-go/v3/cryptography/encryption"
	encryptioncfg "github.com/primandproper/primitives-go/v3/cryptography/encryption/config"
	perrors "github.com/primandproper/primitives-go/v3/errors"
	loggingnoop "github.com/primandproper/primitives-go/v3/observability/logging/noop"
	metricsnoop "github.com/primandproper/primitives-go/v3/observability/metrics/noop"
	tracingnoop "github.com/primandproper/primitives-go/v3/observability/tracing/noop"

	"github.com/shoenig/test"
	"github.com/shoenig/test/must"
)

// configuredKey is the material ringForTest gives the key named id, as
// configuration spells it.
func configuredKey(id string) string {
	material := sha256.Sum256([]byte(id))

	return base64.StdEncoding.EncodeToString(material[:])
}

// encryptorConfig holds a key for every one of ids, with the last of them current.
func encryptorConfig(ids ...string) *EncryptorConfig {
	cfg := &EncryptorConfig{
		Provider:     encryptioncfg.ProviderAES,
		CurrentKeyID: ids[len(ids)-1],
		Keys:         map[string]config.Secret{},
	}

	for _, id := range ids {
		cfg.Keys[id] = config.Secret(configuredKey(id))
	}

	return cfg
}

// fullConfig sets every field an EncryptorConfig has.
func fullConfig() *EncryptorConfig {
	cfg := encryptorConfig("k1", "k2")
	cfg.KeyProviders = map[string]string{"k2": encryptioncfg.ProviderXChaCha}

	return cfg
}

// writeFile writes contents to a file named name and returns its path.
func writeFile(t *testing.T, name, contents string) string {
	t.Helper()

	path := filepath.Join(t.TempDir(), name)
	must.NoError(t, os.WriteFile(path, []byte(contents), 0o600))

	return path
}

// loadFile loads an EncryptorConfig by its path's extension.
func loadFile(t *testing.T, path string) (*EncryptorConfig, error) {
	t.Helper()

	switch filepath.Ext(path) {
	case ".json":
		return config.LoadFromJSONFile[EncryptorConfig](t.Context(), path)
	case ".yaml":
		return config.LoadFromYAMLFile[EncryptorConfig](t.Context(), path)
	default:
		return config.LoadFromTOMLFile[EncryptorConfig](t.Context(), path)
	}
}

// renderFile renders cfg by its path's extension.
func renderFile(t *testing.T, path string, cfg *EncryptorConfig, opts ...config.RenderOption) error {
	t.Helper()

	envs := []config.Environment[EncryptorConfig]{{Name: "test", Path: path, Config: cfg}}

	switch filepath.Ext(path) {
	case ".json":
		return config.RenderJSONFiles(t.Context(), envs, opts...)
	case ".yaml":
		return config.RenderYAMLFiles(t.Context(), envs, opts...)
	default:
		return config.RenderTOMLFiles(t.Context(), envs, opts...)
	}
}

func TestEncryptorConfig_LoadsAlike(T *testing.T) {
	T.Parallel()

	k1, k2 := configuredKey("k1"), configuredKey("k2")

	for name, contents := range map[string]string{
		"cookies.json": `{"provider":"aes","currentKeyID":"k2","keyProviders":{"k2":"xchacha20poly1305"},` +
			`"keys":{"k1":"` + k1 + `","k2":"` + k2 + `"}}`,
		"cookies.yaml": "provider: aes\ncurrentKeyID: k2\nkeyProviders:\n  k2: xchacha20poly1305\n" +
			"keys:\n  k1: " + k1 + "\n  k2: " + k2 + "\n",
		"cookies.toml": "provider = \"aes\"\ncurrentKeyID = \"k2\"\n[keyProviders]\nk2 = \"xchacha20poly1305\"\n" +
			"[keys]\nk1 = \"" + k1 + "\"\nk2 = \"" + k2 + "\"\n",
	} {
		T.Run(name, func(t *testing.T) {
			t.Parallel()

			cfg, err := loadFile(t, writeFile(t, name, contents))
			must.NoError(t, err)
			test.Eq(t, fullConfig(), cfg)
			test.NoError(t, cfg.ValidateWithContext(t.Context()))
		})
	}
}

func TestEncryptorConfig_LoadsFromEnvironment(t *testing.T) {
	t.Setenv("PROVIDER", "aes")
	t.Setenv("CURRENT_KEY_ID", "k2")
	t.Setenv("KEY_PROVIDERS", "k2:xchacha20poly1305")
	t.Setenv("KEYS", "k1:"+configuredKey("k1")+",k2:"+configuredKey("k2"))

	cfg := &EncryptorConfig{}
	must.NoError(t, config.ApplyEnvironmentVariables(cfg))
	test.Eq(t, fullConfig(), cfg)
}

func TestEncryptorConfig_Renders(T *testing.T) {
	T.Parallel()

	for _, name := range []string{"cookies.json", "cookies.yaml", "cookies.toml"} {
		T.Run(name+" leaves the keys out and keeps the rest", func(t *testing.T) {
			t.Parallel()

			path := filepath.Join(t.TempDir(), name)
			must.NoError(t, renderFile(t, path, fullConfig()))

			contents, err := os.ReadFile(path)
			must.NoError(t, err)

			for _, key := range fullConfig().Keys {
				test.StrNotContains(t, string(contents), key.Reveal())
			}

			want := fullConfig()
			want.Keys = nil

			cfg, err := loadFile(t, path)
			must.NoError(t, err)
			test.Eq(t, want, cfg)
		})

		T.Run(name+" round-trips revealed keys", func(t *testing.T) {
			t.Parallel()

			path := filepath.Join(t.TempDir(), name)
			must.NoError(t, renderFile(t, path, fullConfig(), config.WithSecretsRevealed()))

			cfg, err := loadFile(t, path)
			must.NoError(t, err)
			test.Eq(t, fullConfig(), cfg)
		})
	}
}

func TestEncryptorConfig_ValidateWithContext(T *testing.T) {
	T.Parallel()

	T.Run("standard", func(t *testing.T) {
		t.Parallel()

		test.NoError(t, fullConfig().ValidateWithContext(t.Context()))
	})

	T.Run("checks the ring's settings", func(t *testing.T) {
		t.Parallel()

		cfg := encryptorConfig("k1")
		cfg.Provider = "rot13"

		test.ErrorContains(t, cfg.ValidateWithContext(t.Context()), "rot13")
	})

	T.Run("checks the keys", func(t *testing.T) {
		t.Parallel()

		cfg := encryptorConfig("k1")
		cfg.Keys = nil

		test.ErrorIs(t, cfg.ValidateWithContext(t.Context()), perrors.ErrEmptyInputProvided)
	})
}

func TestNewEncryptor(T *testing.T) {
	T.Parallel()

	T.Run("standard", func(t *testing.T) {
		t.Parallel()

		enc, err := NewEncryptor(t.Context(), fullConfig(),
			nil,
			WithPillars(nil),
			WithLogger(loggingnoop.NewLogger()),
			WithTracerProvider(tracingnoop.NewTracerProvider()),
			WithMetricsProvider(metricsnoop.NewMetricsProvider()),
		)
		must.NoError(t, err)

		ciphertext, err := enc.Encrypt(t.Context(), []byte("secret"), nil)
		must.NoError(t, err)

		plaintext, err := enc.Decrypt(t.Context(), ciphertext, nil)
		must.NoError(t, err)
		test.Eq(t, []byte("secret"), plaintext)
	})

	T.Run("nil config", func(t *testing.T) {
		t.Parallel()

		enc, err := NewEncryptor(t.Context(), nil)
		test.ErrorIs(t, err, perrors.ErrNilInputParameter)
		test.Nil(t, enc)
	})

	T.Run("no keys", func(t *testing.T) {
		t.Parallel()

		cfg := encryptorConfig("k1")
		cfg.Keys = nil

		enc, err := NewEncryptor(t.Context(), cfg)
		test.ErrorIs(t, err, perrors.ErrEmptyInputProvided)
		test.Nil(t, enc)
	})

	T.Run("current key that is not configured", func(t *testing.T) {
		t.Parallel()

		cfg := encryptorConfig("k1")
		cfg.CurrentKeyID = "k2"

		enc, err := NewEncryptor(t.Context(), cfg)
		test.ErrorIs(t, err, encryption.ErrNoCurrentKey)
		test.Nil(t, enc)
	})
}

func TestNewEncryptor_RotatesByConfigAlone(t *testing.T) {
	t.Parallel()

	k1, k2 := `"k1":"`+configuredKey("k1")+`"`, `"k2":"`+configuredKey("k2")+`"`

	build := func(keys, current string) cookies.Manager {
		cfg, err := loadFile(t, writeFile(t, "cookies.json",
			`{"provider":"aes","currentKeyID":"`+current+`","keys":{`+keys+`}}`))
		must.NoError(t, err)

		enc, err := NewEncryptor(t.Context(), cfg)
		must.NoError(t, err)

		manager, err := cookies.NewManager(&cookies.Config{Lifetime: config.Duration(time.Hour)}, enc)
		must.NoError(t, err)

		return manager
	}

	before, during, after := build(k1, "k1"), build(k1+","+k2, "k2"), build(k2, "k2")

	var decoded string

	issuedBefore, err := before.Encode(t.Context(), "session", "old")
	must.NoError(t, err)
	must.NoError(t, during.Decode(t.Context(), "session", issuedBefore, &decoded))
	test.EqOp(t, "old", decoded)

	// New cookies are under k2, so k1 can go once the old ones have expired.
	issuedDuring, err := during.Encode(t.Context(), "session", "new")
	must.NoError(t, err)
	must.NoError(t, after.Decode(t.Context(), "session", issuedDuring, &decoded))
	test.EqOp(t, "new", decoded)
	test.ErrorIs(t, after.Decode(t.Context(), "session", issuedBefore, &decoded), encryption.ErrAuthenticationFailed)
}
