package config_test

import (
	"context"
	"math"
	"path/filepath"
	"slices"
	"strings"
	"testing"

	"github.com/primandproper/primitives-go/v3/config"
	"github.com/primandproper/primitives-go/v3/testutils/gen"

	"github.com/shoenig/test"
	"github.com/shoenig/test/must"
	"pgregory.net/rapid"
)

// serviceProperty is shaped like this module's configs: every field is left out
// when unset, a pointer marks a setting whose zero is not the same as unset, and
// credentials are Secrets. It carries no `env:` tags, so nothing in the
// environment the tests run in can reach it.
type serviceProperty struct {
	Retries  *int64            `json:"retries,omitempty"  toml:"retries,omitempty"  yaml:"retries,omitempty"`
	Verbose  *bool             `json:"verbose,omitempty"  toml:"verbose,omitempty"  yaml:"verbose,omitempty"`
	Interval *config.Duration  `json:"interval,omitempty" toml:"interval,omitempty" yaml:"interval,omitempty"`
	Fallback *backendProperty  `json:"fallback,omitempty" toml:"fallback,omitempty" yaml:"fallback,omitempty"`
	Limits   map[string]int64  `json:"limits,omitempty"   toml:"limits,omitempty"   yaml:"limits,omitempty"`
	Name     string            `json:"name,omitempty"     toml:"name,omitempty"     yaml:"name,omitempty"`
	APIKey   config.Secret     `json:"apiKey,omitzero"    toml:"apiKey,omitempty"   yaml:"apiKey,omitempty"`
	Primary  backendProperty   `json:"primary,omitzero"   toml:"primary,omitempty"  yaml:"primary,omitempty"`
	Tags     []string          `json:"tags,omitempty"     toml:"tags,omitempty"     yaml:"tags,omitempty"`
	Replicas []backendProperty `json:"replicas,omitempty" toml:"replicas,omitempty" yaml:"replicas,omitempty"`
	Budget   uint64            `json:"budget,omitempty"   toml:"budget,omitempty"   yaml:"budget,omitempty"`
	Ratio    float64           `json:"ratio,omitempty"    toml:"ratio,omitempty"    yaml:"ratio,omitempty"`
	Enabled  bool              `json:"enabled,omitempty"  toml:"enabled,omitempty"  yaml:"enabled,omitempty"`
}

type backendProperty struct {
	MaxConns *uint16         `json:"maxConns,omitempty" toml:"maxConns,omitempty" yaml:"maxConns,omitempty"`
	Host     string          `json:"host,omitempty"     toml:"host,omitempty"     yaml:"host,omitempty"`
	Password config.Secret   `json:"password,omitzero"  toml:"password,omitempty" yaml:"password,omitempty"`
	Timeout  config.Duration `json:"timeout,omitempty"  toml:"timeout,omitempty"  yaml:"timeout,omitempty"`
}

// serviceFormats are the three formats a whole config renders to and loads from.
var serviceFormats = map[string]struct {
	render func(context.Context, []config.Environment[serviceProperty], ...config.RenderOption) error
	load   func(context.Context, string, ...config.Option) (*serviceProperty, error)
}{
	"json": {config.RenderJSONFiles[serviceProperty], config.LoadFromJSONFile[serviceProperty]},
	"yaml": {config.RenderYAMLFiles[serviceProperty], config.LoadFromYAMLFile[serviceProperty]},
	"toml": {config.RenderTOMLFiles[serviceProperty], config.LoadFromTOMLFile[serviceProperty]},
}

// settings generates the strings a config holds, weighted toward the ones a
// format quotes or would read as another type. Invalid UTF-8 is left out: JSON
// and TOML files are UTF-8 text.
func settings() *rapid.Generator[string] {
	return rapid.OneOf(
		rapid.String(),
		rapid.StringOfN(rapid.SampledFrom([]rune("a1 \n\r\t\"'\\<>&:#-?|{}[],~=%@`\x00\x1f\x7f\u0085\u2028\ufeffé😀")), 0, 12, -1),
		rapid.SampledFrom([]string{"null", "~", "true", "no", "0x1f", "1e3", "2001-01-01", "---", "<<"}),
	)
}

func secrets() *rapid.Generator[config.Secret] {
	return rapid.Map(settings(), func(s string) config.Secret { return config.Secret(s) })
}

func backends() *rapid.Generator[backendProperty] {
	return rapid.Custom(func(t *rapid.T) backendProperty {
		return backendProperty{
			MaxConns: rapid.Ptr(rapid.Uint16(), true).Draw(t, "maxConns"),
			Host:     settings().Draw(t, "host"),
			Password: secrets().Draw(t, "password"),
			Timeout:  gen.Duration().Draw(t, "timeout"),
		}
	})
}

// orZero draws a pointer that is nil, to an explicit zero, or to anything gen
// makes. The zero is drawn by name because it is the value a renderer confuses
// with unset.
func orZero[T any](values *rapid.Generator[T]) *rapid.Generator[*T] {
	var zero T

	return rapid.OneOf(rapid.Ptr(values, true), rapid.Map(rapid.Just(zero), func(v T) *T { return &v }))
}

// services generates a whole config. An empty slice or map is always nil: the
// tags leave both out of the file, as every config's in this module do, so an
// empty one has no written form of its own.
func services() *rapid.Generator[*serviceProperty] {
	return rapid.Custom(func(t *rapid.T) *serviceProperty {
		cfg := &serviceProperty{
			Name:     settings().Draw(t, "name"),
			APIKey:   secrets().Draw(t, "apiKey"),
			Primary:  backends().Draw(t, "primary"),
			Fallback: orZero(backends()).Draw(t, "fallback"),
			Retries:  orZero(rapid.Int64()).Draw(t, "retries"),
			Verbose:  orZero(rapid.Bool()).Draw(t, "verbose"),
			Interval: orZero(gen.Duration()).Draw(t, "interval"),
			// A TOML integer is a signed 64-bit one, so the upper half of a uint64
			// has no TOML form.
			Budget: rapid.Uint64Max(math.MaxInt64).Draw(t, "budget"),
			// NaN and the infinities are left out: JSON has none of them.
			Ratio:   rapid.Float64().Draw(t, "ratio"),
			Enabled: rapid.Bool().Draw(t, "enabled"),
		}

		if tags := rapid.SliceOfN(settings(), 0, 3).Draw(t, "tags"); len(tags) > 0 {
			cfg.Tags = tags
		}

		if replicas := rapid.SliceOfN(backends(), 0, 3).Draw(t, "replicas"); len(replicas) > 0 {
			cfg.Replicas = replicas
		}

		if limits := rapid.MapOfN(settings(), rapid.Int64(), 0, 3).Draw(t, "limits"); len(limits) > 0 {
			cfg.Limits = limits
		}

		return cfg
	})
}

// withoutSecrets is cfg as a file rendered by default holds it.
func withoutSecrets(cfg *serviceProperty) *serviceProperty {
	stripped := *cfg
	stripped.APIKey = ""
	stripped.Primary.Password = ""

	if cfg.Fallback != nil {
		fallback := *cfg.Fallback
		fallback.Password = ""
		stripped.Fallback = &fallback
	}

	stripped.Replicas = slices.Clone(cfg.Replicas)
	for i := range stripped.Replicas {
		stripped.Replicas[i].Password = ""
	}

	return &stripped
}

// revealed is every Secret in cfg, by value, since comparing two configs with
// different Secrets prints two identical redactions.
func revealed(cfg *serviceProperty) []string {
	values := []string{cfg.APIKey.Reveal(), cfg.Primary.Password.Reveal()}

	if cfg.Fallback != nil {
		values = append(values, cfg.Fallback.Password.Reveal())
	}

	for i := range cfg.Replicas {
		values = append(values, cfg.Replicas[i].Password.Reveal())
	}

	return values
}

// misreadByYAML reports whether cfg, as rendered, holds a string yaml.v3 writes
// as something that does not read back: a multi-line one starting with
// whitespace, or a map key of "<<". See #289.
func misreadByYAML(cfg *serviceProperty) bool {
	held := append([]string{cfg.Name, cfg.Primary.Host}, cfg.Tags...)
	held = append(held, revealed(cfg)...)

	if cfg.Fallback != nil {
		held = append(held, cfg.Fallback.Host)
	}

	for i := range cfg.Replicas {
		held = append(held, cfg.Replicas[i].Host)
	}

	for key := range cfg.Limits {
		if key == "<<" {
			return true
		}

		held = append(held, key)
	}

	for _, value := range held {
		if strings.Contains(value, "\n") && strings.ContainsAny(string([]rune(value)[:1]), "\n\t \u2028\u2029") {
			return true
		}
	}

	return false
}

// TestProperty_Render_LoadRoundTrip checks a rendered config loads back equal in
// every format: whole when its secrets are revealed, and without them otherwise.
func TestProperty_Render_LoadRoundTrip(T *testing.T) {
	T.Parallel()

	for name, format := range serviceFormats {
		T.Run(name, func(t *testing.T) {
			t.Parallel()

			dir := t.TempDir()

			rapid.Check(t, func(rt *rapid.T) {
				original := services().Draw(rt, "config")

				var (
					want = withoutSecrets(original)
					opts []config.RenderOption
				)

				if rapid.Bool().Draw(rt, "revealSecrets") {
					want = original
					opts = append(opts, config.WithSecretsRevealed())
				}

				if name == "yaml" && misreadByYAML(want) {
					rt.Skip("blocked by #289")
				}

				path := filepath.Join(dir, "config."+name)
				must.NoError(rt, format.render(t.Context(), []config.Environment[serviceProperty]{{Name: "x", Path: path, Config: original}}, opts...))

				got, err := format.load(t.Context(), path)
				must.NoError(rt, err)
				test.Eq(rt, revealed(want), revealed(got))
				test.Eq(rt, want, got)
			})
		})
	}
}
