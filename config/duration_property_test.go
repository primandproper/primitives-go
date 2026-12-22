package config_test

import (
	"context"
	"path/filepath"
	"testing"

	"github.com/primandproper/primitives-go/v3/config"
	"github.com/primandproper/primitives-go/v3/testutils/gen"

	"github.com/shoenig/test"
	"github.com/shoenig/test/must"
	"pgregory.net/rapid"
)

// durationProperty is tagged the way every duration in this module's configs
// is: omitted when unset, so the zero value and a nil pointer are both in play.
type durationProperty struct {
	Optional *config.Duration `env:"OPTIONAL" json:"optional,omitempty" toml:"optional,omitempty" yaml:"optional,omitempty"`
	Required config.Duration  `env:"REQUIRED" json:"required,omitempty" toml:"required,omitempty" yaml:"required,omitempty"`
}

// durationFormats are the three file formats a config renders to and loads
// from, as the pair of functions that do each.
var durationFormats = map[string]struct {
	render func(context.Context, []config.Environment[durationProperty], ...config.RenderOption) error
	load   func(context.Context, string, ...config.Option) (*durationProperty, error)
}{
	"json": {config.RenderJSONFiles[durationProperty], config.LoadFromJSONFile[durationProperty]},
	"yaml": {config.RenderYAMLFiles[durationProperty], config.LoadFromYAMLFile[durationProperty]},
	"toml": {config.RenderTOMLFiles[durationProperty], config.LoadFromTOMLFile[durationProperty]},
}

func TestProperty_Duration_RenderLoadRoundTrip(T *testing.T) {
	T.Parallel()

	for name, format := range durationFormats {
		T.Run(name, func(t *testing.T) {
			t.Parallel()

			dir := t.TempDir()

			rapid.Check(t, func(rt *rapid.T) {
				want := &durationProperty{
					Required: gen.Duration().Draw(rt, "required"),
					Optional: rapid.Ptr(gen.Duration(), true).Draw(rt, "optional"),
				}

				path := filepath.Join(dir, "config."+name)
				must.NoError(rt, format.render(t.Context(), []config.Environment[durationProperty]{{Name: "x", Path: path, Config: want}}))

				got, err := format.load(t.Context(), path)
				must.NoError(rt, err)
				test.Eq(rt, want, got)
			})
		})
	}
}
