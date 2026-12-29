package config

import (
	"os"
	"path/filepath"
	"testing"
	"time"

	"github.com/shoenig/test"
	"github.com/shoenig/test/must"
)

// durationConfig is shaped like a config in this module: a duration, an
// optional one whose zero means something, and a field that is neither.
type durationConfig struct {
	Grace     *Duration `env:"GRACE"     json:"grace,omitempty"     toml:"grace,omitempty"     yaml:"grace,omitempty"`
	Name      string    `env:"NAME"      json:"name,omitempty"      toml:"name,omitempty"      yaml:"name,omitempty"`
	Tolerance Duration  `env:"TOLERANCE" json:"tolerance,omitempty" toml:"tolerance,omitempty" yaml:"tolerance,omitempty"`
}

func writeConfigFile(t *testing.T, name, contents string) string {
	t.Helper()

	path := filepath.Join(t.TempDir(), name)
	must.NoError(t, os.WriteFile(path, []byte(contents), 0o600))

	return path
}

func TestDuration_LoadsAlikeFromEverySource(T *testing.T) {
	T.Parallel()

	grace := Duration(0)
	want := &durationConfig{Tolerance: Duration(10 * time.Minute), Grace: &grace, Name: "app"}

	T.Run("JSON", func(t *testing.T) {
		t.Parallel()

		got, err := LoadFromJSONFile[durationConfig](t.Context(), writeConfigFile(t, "c.json", `{"tolerance":"10m","grace":"0s","name":"app"}`))
		must.NoError(t, err)
		test.Eq(t, want, got)
	})

	T.Run("YAML", func(t *testing.T) {
		t.Parallel()

		got, err := LoadFromYAMLFile[durationConfig](t.Context(), writeConfigFile(t, "c.yaml", "tolerance: 10m\ngrace: 0s\nname: app\n"))
		must.NoError(t, err)
		test.Eq(t, want, got)
	})

	T.Run("TOML", func(t *testing.T) {
		t.Parallel()

		got, err := LoadFromTOMLFile[durationConfig](t.Context(), writeConfigFile(t, "c.toml", "tolerance = \"10m\"\ngrace = \"0s\"\nname = \"app\"\n"))
		must.NoError(t, err)
		test.Eq(t, want, got)
	})

	T.Run("environment", func(t *testing.T) {
		t.Parallel()

		got := &durationConfig{}
		must.NoError(t, applyEnvironment(got, newOptions(), map[string]string{"TOLERANCE": "10m", "GRACE": "0s", "NAME": "app"}))
		test.Eq(t, want, got)
	})
}

func TestDuration_RenderRoundTrips(T *testing.T) {
	T.Parallel()

	grace := Duration(1500 * time.Millisecond)
	want := &durationConfig{Tolerance: Duration(10 * time.Minute), Grace: &grace, Name: "app"}

	T.Run("JSON, as a duration string", func(t *testing.T) {
		t.Parallel()

		path := filepath.Join(t.TempDir(), "c.json")
		must.NoError(t, RenderJSONFiles(t.Context(), []Environment[durationConfig]{{Name: "x", Path: path, Config: want}}))

		contents, err := os.ReadFile(path)
		must.NoError(t, err)
		test.StrContains(t, string(contents), `"tolerance": "10m0s"`)
		test.StrContains(t, string(contents), `"grace": "1.5s"`)

		got, err := LoadFromJSONFile[durationConfig](t.Context(), path)
		must.NoError(t, err)
		test.Eq(t, want, got)
	})

	T.Run("YAML, as a duration string", func(t *testing.T) {
		t.Parallel()

		path := filepath.Join(t.TempDir(), "c.yaml")
		must.NoError(t, RenderYAMLFiles(t.Context(), []Environment[durationConfig]{{Name: "x", Path: path, Config: want}}))

		contents, err := os.ReadFile(path)
		must.NoError(t, err)
		test.StrContains(t, string(contents), "tolerance: 10m0s")

		got, err := LoadFromYAMLFile[durationConfig](t.Context(), path)
		must.NoError(t, err)
		test.Eq(t, want, got)
	})

	T.Run("TOML, as a duration string", func(t *testing.T) {
		t.Parallel()

		path := filepath.Join(t.TempDir(), "c.toml")
		must.NoError(t, RenderTOMLFiles(t.Context(), []Environment[durationConfig]{{Name: "x", Path: path, Config: want}}))

		contents, err := os.ReadFile(path)
		must.NoError(t, err)
		test.StrContains(t, string(contents), `tolerance = "10m0s"`)

		got, err := LoadFromTOMLFile[durationConfig](t.Context(), path)
		must.NoError(t, err)
		test.Eq(t, want, got)
	})
}

func TestDuration_RejectsABareNumber(T *testing.T) {
	T.Parallel()

	T.Run("in JSON, whatever its value", func(t *testing.T) {
		t.Parallel()

		for _, number := range []string{"300", "0", "600000000000"} {
			_, err := LoadFromJSONFile[durationConfig](t.Context(), writeConfigFile(t, "c.json", `{"tolerance":`+number+`}`))
			must.Error(t, err, must.Sprint(number))
			test.StrContains(t, err.Error(), "duration "+number+" is a JSON number: write a Go duration string", test.Sprint(number))
		}
	})

	T.Run("without a unit, in the other formats", func(t *testing.T) {
		t.Parallel()

		_, err := LoadFromYAMLFile[durationConfig](t.Context(), writeConfigFile(t, "c.yaml", "tolerance: 300\n"))
		must.Error(t, err)
		test.StrContains(t, err.Error(), `duration "300" has no unit`)

		_, err = LoadFromTOMLFile[durationConfig](t.Context(), writeConfigFile(t, "c.toml", "tolerance = 300\n"))
		must.Error(t, err)
		test.StrContains(t, err.Error(), `duration "300" has no unit`)

		err = applyEnvironment(&durationConfig{}, newOptions(), map[string]string{"TOLERANCE": "300"})
		must.Error(t, err)
		test.StrContains(t, err.Error(), `duration "300" has no unit`)
	})
}
