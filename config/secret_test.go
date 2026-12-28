package config

import (
	"context"
	"os"
	"path/filepath"
	"strings"
	"testing"

	"github.com/shoenig/test"
	"github.com/shoenig/test/must"
)

const secretValue = "hunter2-do-not-print"

// secretConfig is shaped like this module's configs: Secret fields tagged the
// way every one of them is, nested, behind a pointer, in a slice and a map.
type secretConfig struct {
	Database *secretDatabase   `env:",init"   envPrefix:"DATABASE_"    json:"database,omitempty" yaml:"database,omitempty"`
	Peers    map[string]Secret `env:"-"       json:"peers,omitempty"   yaml:"peers,omitempty"`
	Name     string            `env:"NAME"    json:"name,omitempty"    yaml:"name,omitempty"`
	APIKey   Secret            `env:"API_KEY" json:"apiKey,omitzero"   yaml:"apiKey,omitempty"`
	Rotated  []Secret          `env:"ROTATED" json:"rotated,omitempty" yaml:"rotated,omitempty"`
}

type secretDatabase struct {
	Host     string `env:"HOST"     json:"host,omitempty"    yaml:"host,omitempty"`
	Password Secret `env:"PASSWORD" json:"password,omitzero" yaml:"password,omitempty"`
}

func sampleSecretConfig() *secretConfig {
	return &secretConfig{
		Database: &secretDatabase{Host: "db.example.com", Password: secretValue},
		Peers:    map[string]Secret{"east": secretValue},
		Name:     "app",
		APIKey:   secretValue,
		Rotated:  []Secret{secretValue, secretValue},
	}
}

func TestSecret_Loads(T *testing.T) {
	T.Parallel()

	files := map[string]struct {
		load     func(t *testing.T, path string) (*secretConfig, error)
		contents string
	}{
		"JSON": {
			contents: `{"apiKey":"` + secretValue + `","database":{"password":"` + secretValue + `"},"rotated":["a"]}`,
			load: func(t *testing.T, path string) (*secretConfig, error) {
				t.Helper()
				return LoadFromJSONFile[secretConfig](t.Context(), path)
			},
		},
		"YAML": {
			contents: "apiKey: " + secretValue + "\ndatabase:\n  password: " + secretValue + "\nrotated: [a]\n",
			load: func(t *testing.T, path string) (*secretConfig, error) {
				t.Helper()
				return LoadFromYAMLFile[secretConfig](t.Context(), path)
			},
		},
		"TOML": {
			contents: `APIKey = "` + secretValue + `"` + "\nRotated = [\"a\"]\n[Database]\nPassword = \"" + secretValue + "\"\n",
			load: func(t *testing.T, path string) (*secretConfig, error) {
				t.Helper()
				return LoadFromTOMLFile[secretConfig](t.Context(), path)
			},
		},
	}

	for name, file := range files {
		T.Run("from a "+name+" file", func(t *testing.T) {
			t.Parallel()

			path := filepath.Join(t.TempDir(), "config")
			must.NoError(t, os.WriteFile(path, []byte(file.contents), 0o600))

			cfg, err := file.load(t, path)
			must.NoError(t, err)

			test.EqOp(t, secretValue, cfg.APIKey.Reveal())
			must.NotNil(t, cfg.Database)
			test.EqOp(t, secretValue, cfg.Database.Password.Reveal())
			test.Eq(t, []Secret{"a"}, cfg.Rotated)
		})
	}

	T.Run("from the environment", func(t *testing.T) {
		t.Parallel()

		var cfg secretConfig
		must.NoError(t, applyEnvironment(&cfg, newOptions(), map[string]string{
			"API_KEY":           secretValue,
			"DATABASE_PASSWORD": secretValue,
			"ROTATED":           "a,b",
		}))

		test.EqOp(t, secretValue, cfg.APIKey.Reveal())
		must.NotNil(t, cfg.Database)
		test.EqOp(t, secretValue, cfg.Database.Password.Reveal())
		test.Eq(t, []Secret{"a", "b"}, cfg.Rotated)
	})
}

func TestRender_Secrets(T *testing.T) {
	T.Parallel()

	renderers := map[string]struct {
		render func(t *testing.T, path string, opts ...RenderOption) error
		load   func(t *testing.T, path string) (*secretConfig, error)
		// key spells a secret's key the way the format writes it.
		key func(name string) string
	}{
		"JSON": {
			render: func(t *testing.T, path string, opts ...RenderOption) error {
				t.Helper()
				return RenderJSONFiles(t.Context(), []Environment[secretConfig]{{Config: sampleSecretConfig(), Name: "test", Path: path}}, opts...)
			},
			load: func(t *testing.T, path string) (*secretConfig, error) {
				t.Helper()
				return LoadFromJSONFile[secretConfig](t.Context(), path)
			},
			key: func(name string) string { return `"` + name + `"` },
		},
		"YAML": {
			render: func(t *testing.T, path string, opts ...RenderOption) error {
				t.Helper()
				return RenderYAMLFiles(t.Context(), []Environment[secretConfig]{{Config: sampleSecretConfig(), Name: "test", Path: path}}, opts...)
			},
			load: func(t *testing.T, path string) (*secretConfig, error) {
				t.Helper()
				return LoadFromYAMLFile[secretConfig](t.Context(), path)
			},
			key: func(name string) string { return name + ":" },
		},
		"TOML": {
			render: func(t *testing.T, path string, opts ...RenderOption) error {
				t.Helper()
				return RenderTOMLFiles(t.Context(), []Environment[secretConfig]{{Config: sampleSecretConfig(), Name: "test", Path: path}}, opts...)
			},
			load: func(t *testing.T, path string) (*secretConfig, error) {
				t.Helper()
				return LoadFromTOMLFile[secretConfig](t.Context(), path)
			},
			// TOML has no tags here, so it writes the Go field names.
			key: func(name string) string { return strings.ToUpper(name[:1]) + name[1:] + " =" },
		},
	}

	for name, r := range renderers {
		T.Run(name+" leaves every secret out by default, key and all", func(t *testing.T) {
			t.Parallel()

			path := filepath.Join(t.TempDir(), "config")
			must.NoError(t, r.render(t, path))

			contents, err := os.ReadFile(path)
			must.NoError(t, err)

			test.StrNotContains(t, string(contents), secretValue)
			test.StrNotContains(t, string(contents), "east")
			test.StrContains(t, string(contents), "db.example.com")

			for _, field := range []string{"password", "rotated", "peers"} {
				test.StrNotContains(t, string(contents), r.key(field), test.Sprintf("%s in\n%s", field, contents))
			}

			if name == "TOML" {
				test.StrNotContains(t, string(contents), "APIKey =")
			} else {
				test.StrNotContains(t, string(contents), r.key("apiKey"))
			}

			loaded, err := r.load(t, path)
			must.NoError(t, err)
			test.EqOp(t, "", loaded.APIKey.Reveal())
			test.EqOp(t, "db.example.com", loaded.Database.Host)
		})

		T.Run(name+" writes every secret with WithSecretsRevealed, and reads it back", func(t *testing.T) {
			t.Parallel()

			path := filepath.Join(t.TempDir(), "config")
			must.NoError(t, r.render(t, path, WithSecretsRevealed()))

			contents, err := os.ReadFile(path)
			must.NoError(t, err)
			test.StrContains(t, string(contents), secretValue)

			loaded, err := r.load(t, path)
			must.NoError(t, err)
			test.Eq(t, sampleSecretConfig(), loaded)
		})
	}
}

func TestRender_SecretsRevealedForOneEnvironment(T *testing.T) {
	T.Parallel()

	for name, render := range map[string]func(context.Context, []Environment[secretConfig], ...RenderOption) error{
		"JSON": RenderJSONFiles[secretConfig],
		"TOML": RenderTOMLFiles[secretConfig],
		"YAML": RenderYAMLFiles[secretConfig],
	} {
		T.Run(name, func(t *testing.T) {
			t.Parallel()

			dir := t.TempDir()
			localdev := filepath.Join(dir, "localdev")
			production := filepath.Join(dir, "production")

			// The revealing environment comes first, so an option that leaked into
			// the ones after it would show.
			must.NoError(t, render(t.Context(), []Environment[secretConfig]{
				{Config: sampleSecretConfig(), Name: "localdev", Path: localdev, Options: []RenderOption{WithSecretsRevealed()}},
				{Config: sampleSecretConfig(), Name: "production", Path: production},
			}))

			test.FileContains(t, localdev, secretValue)

			contents, err := os.ReadFile(production)
			must.NoError(t, err)
			test.StrContains(t, string(contents), "db.example.com")
			test.StrNotContains(t, string(contents), secretValue)
		})
	}
}
