package config

import (
	"os"
	"path/filepath"
	"strings"
	"testing"

	platformerrors "github.com/primandproper/primitives-go/v3/errors"

	"github.com/shoenig/test"
	"github.com/shoenig/test/must"
)

// renderConfig carries no `env:` tags on purpose. The round-trip property the
// render functions promise is about the file, and a field with an envDefault
// comes back as that default no matter what was written — the caarlos0/env
// behavior LoadFromJSONFile documents. TestRenderJSONFiles_EnvDefaultOverlay
// covers that interaction separately.
type renderConfig struct {
	Limits  map[string]int `json:"limits"  toml:"limits"  yaml:"limits"`
	Name    string         `json:"name"    toml:"name"    yaml:"name"`
	Tags    []string       `json:"tags"    toml:"tags"    yaml:"tags"`
	Port    int            `json:"port"    toml:"port"    yaml:"port"`
	Verbose bool           `json:"verbose" toml:"verbose" yaml:"verbose"`
}

func sampleRenderConfigs() (dev, prod *renderConfig) {
	return &renderConfig{
		Limits:  map[string]int{"burst": 10, "sustained": 2},
		Name:    "localdev",
		Tags:    []string{"local", "insecure"},
		Port:    8080,
		Verbose: true,
	}, &renderConfig{
		Limits:  map[string]int{"burst": 500, "sustained": 100},
		Name:    "production",
		Tags:    []string{"hardened"},
		Port:    443,
		Verbose: false,
	}
}

func TestRenderJSONFiles(t *testing.T) {
	t.Parallel()

	t.Run("round-trips through LoadFromJSONFile", func(t *testing.T) {
		t.Parallel()

		dir := t.TempDir()
		dev, prod := sampleRenderConfigs()

		// The prod path names a directory that does not exist yet, exercising the
		// parent-directory creation.
		devPath := filepath.Join(dir, "localdev.json")
		prodPath := filepath.Join(dir, "environments", "prod", "config.json")

		must.NoError(t, RenderJSONFiles(t.Context(), []Environment[renderConfig]{
			{Config: dev, Name: "localdev", Path: devPath},
			{Config: prod, Name: "production", Path: prodPath},
		}))

		for path, want := range map[string]*renderConfig{devPath: dev, prodPath: prod} {
			test.FileExists(t, path)

			got, err := LoadFromJSONFile[renderConfig](t.Context(), path)
			must.NoError(t, err)
			test.Eq(t, want, got)
		}
	})

	t.Run("writes indented output ending in exactly one newline", func(t *testing.T) {
		t.Parallel()

		dev, _ := sampleRenderConfigs()
		path := filepath.Join(t.TempDir(), "config.json")

		must.NoError(t, RenderJSONFiles(t.Context(), []Environment[renderConfig]{
			{Config: dev, Name: "localdev", Path: path},
		}))

		contents, err := os.ReadFile(path)
		must.NoError(t, err)

		test.StrContains(t, string(contents), "\n\t\"name\": \"localdev\",")
		test.True(t, strings.HasSuffix(string(contents), "}\n"))
		test.False(t, strings.HasSuffix(string(contents), "\n\n"))
	})

	t.Run("is byte-stable across runs", func(t *testing.T) {
		t.Parallel()

		dev, _ := sampleRenderConfigs()
		path := filepath.Join(t.TempDir(), "config.json")
		envs := []Environment[renderConfig]{{Config: dev, Name: "localdev", Path: path}}

		must.NoError(t, RenderJSONFiles(t.Context(), envs))
		first, err := os.ReadFile(path)
		must.NoError(t, err)

		must.NoError(t, RenderJSONFiles(t.Context(), envs))
		second, err := os.ReadFile(path)
		must.NoError(t, err)

		test.Eq(t, first, second)
	})

	t.Run("renders a config that does not implement validation", func(t *testing.T) {
		t.Parallel()

		path := filepath.Join(t.TempDir(), "config.json")

		must.NoError(t, RenderJSONFiles(t.Context(), []Environment[sampleConfig]{
			{Config: &sampleConfig{Name: "unvalidatable"}, Name: "localdev", Path: path},
		}))

		test.FileExists(t, path)
	})
}

func TestRenderTOMLFiles(t *testing.T) {
	t.Parallel()

	dir := t.TempDir()
	dev, prod := sampleRenderConfigs()
	devPath := filepath.Join(dir, "localdev.toml")
	prodPath := filepath.Join(dir, "nested", "prod.toml")

	must.NoError(t, RenderTOMLFiles(t.Context(), []Environment[renderConfig]{
		{Config: dev, Name: "localdev", Path: devPath},
		{Config: prod, Name: "production", Path: prodPath},
	}))

	for path, want := range map[string]*renderConfig{devPath: dev, prodPath: prod} {
		contents, err := os.ReadFile(path)
		must.NoError(t, err)
		test.True(t, strings.HasSuffix(string(contents), "\n"))
		test.False(t, strings.HasSuffix(string(contents), "\n\n"))

		got, err := LoadFromTOMLFile[renderConfig](t.Context(), path)
		must.NoError(t, err)
		test.Eq(t, want, got)
	}
}

func TestRenderYAMLFiles(t *testing.T) {
	t.Parallel()

	dir := t.TempDir()
	dev, prod := sampleRenderConfigs()
	devPath := filepath.Join(dir, "localdev.yaml")
	prodPath := filepath.Join(dir, "nested", "prod.yaml")

	must.NoError(t, RenderYAMLFiles(t.Context(), []Environment[renderConfig]{
		{Config: dev, Name: "localdev", Path: devPath},
		{Config: prod, Name: "production", Path: prodPath},
	}))

	for path, want := range map[string]*renderConfig{devPath: dev, prodPath: prod} {
		contents, err := os.ReadFile(path)
		must.NoError(t, err)
		test.True(t, strings.HasSuffix(string(contents), "\n"))
		test.False(t, strings.HasSuffix(string(contents), "\n\n"))

		got, err := LoadFromYAMLFile[renderConfig](t.Context(), path)
		must.NoError(t, err)
		test.Eq(t, want, got)
	}
}

// TestRenderJSONFiles_EnvDefaultOverlay pins that a rendered value survives
// the loader's env overlay on a field carrying an envDefault.
func TestRenderJSONFiles_EnvDefaultOverlay(t *testing.T) {
	t.Parallel()

	path := filepath.Join(t.TempDir(), "config.json")

	must.NoError(t, RenderJSONFiles(t.Context(), []Environment[sampleConfig]{
		{Config: &sampleConfig{Name: "rendered", Port: 9999}, Name: "localdev", Path: path},
	}))

	test.FileContains(t, path, `"Port": 9999`)

	cfg, err := LoadFromJSONFile[sampleConfig](t.Context(), path)
	must.NoError(t, err)
	test.EqOp(t, "rendered", cfg.Name)
	test.EqOp(t, 9999, cfg.Port)
}

func TestRenderJSONFiles_ValidatesEverythingFirst(t *testing.T) {
	t.Parallel()

	dir := t.TempDir()
	validPath := filepath.Join(dir, "valid.json")
	invalidPath := filepath.Join(dir, "invalid.json")

	err := RenderJSONFiles(t.Context(), []Environment[validatableConfig]{
		{Config: &validatableConfig{Name: "ok"}, Name: "localdev", Path: validPath, Options: []RenderOption{WithSecretsRevealed()}},
		{Config: &validatableConfig{}, Name: "production", Path: invalidPath},
	})
	must.Error(t, err)
	test.StrContains(t, err.Error(), "production")

	// The valid environment came first and still must not have been written: a
	// partial render is the failure this exists to prevent.
	test.FileNotExists(t, validPath)
	test.FileNotExists(t, invalidPath)
}

// unmarshalableConfig holds a field encoding/json refuses, so marshaling fails
// after validation has passed for every environment.
type unmarshalableConfig struct {
	Signal chan struct{} `json:"signal"`
}

func TestRenderJSONFiles_MarshalErrorWritesNothing(t *testing.T) {
	t.Parallel()

	dir := t.TempDir()
	firstPath := filepath.Join(dir, "first.json")
	secondPath := filepath.Join(dir, "second.json")

	err := RenderJSONFiles(t.Context(), []Environment[unmarshalableConfig]{
		{Config: &unmarshalableConfig{}, Name: "localdev", Path: firstPath},
		{Config: &unmarshalableConfig{}, Name: "production", Path: secondPath},
	})
	must.Error(t, err)
	test.StrContains(t, err.Error(), "marshaling localdev config")

	test.FileNotExists(t, firstPath)
	test.FileNotExists(t, secondPath)
}

func TestRenderJSONFiles_RejectsMalformedEnvironments(t *testing.T) {
	t.Parallel()

	dev, _ := sampleRenderConfigs()
	path := filepath.Join(t.TempDir(), "config.json")

	t.Run("no environments", func(t *testing.T) {
		t.Parallel()

		err := RenderJSONFiles(t.Context(), []Environment[renderConfig]{})
		must.Error(t, err)
		test.ErrorIs(t, err, platformerrors.ErrEmptyInputProvided)
	})

	t.Run("missing name", func(t *testing.T) {
		t.Parallel()

		err := RenderJSONFiles(t.Context(), []Environment[renderConfig]{
			{Config: dev, Path: path},
		})
		must.Error(t, err)
		test.ErrorIs(t, err, platformerrors.ErrEmptyInputParameter)
	})

	t.Run("missing path", func(t *testing.T) {
		t.Parallel()

		err := RenderJSONFiles(t.Context(), []Environment[renderConfig]{
			{Config: dev, Name: "localdev"},
		})
		must.Error(t, err)
		test.ErrorIs(t, err, platformerrors.ErrEmptyInputParameter)
	})

	t.Run("nil config", func(t *testing.T) {
		t.Parallel()

		err := RenderJSONFiles(t.Context(), []Environment[renderConfig]{
			{Name: "localdev", Path: path},
		})
		must.Error(t, err)
		test.ErrorIs(t, err, platformerrors.ErrNilInputParameter)
	})

	t.Run("two environments rendering to the same path", func(t *testing.T) {
		t.Parallel()

		dir := t.TempDir()

		err := RenderJSONFiles(t.Context(), []Environment[renderConfig]{
			{Config: dev, Name: "localdev", Path: filepath.Join(dir, "config.json")},
			{Config: dev, Name: "production", Path: filepath.Join(dir, ".", "config.json")},
		})
		must.Error(t, err)
		test.StrContains(t, err.Error(), "both render to")
	})
}

func TestRenderJSONFiles_Modes(t *testing.T) {
	t.Parallel()

	t.Run("defaults to owner-only", func(t *testing.T) {
		t.Parallel()

		dev, _ := sampleRenderConfigs()
		dir := t.TempDir()
		path := filepath.Join(dir, "nested", "config.json")

		must.NoError(t, RenderJSONFiles(t.Context(), []Environment[renderConfig]{
			{Config: dev, Name: "localdev", Path: path},
		}))

		test.FileMode(t, path, 0o600)
		test.DirMode(t, filepath.Dir(path), os.ModeDir|0o750)
	})

	t.Run("honors WithFileMode and WithDirMode", func(t *testing.T) {
		t.Parallel()

		dev, _ := sampleRenderConfigs()
		dir := t.TempDir()
		path := filepath.Join(dir, "nested", "config.json")

		must.NoError(t, RenderJSONFiles(t.Context(),
			[]Environment[renderConfig]{{Config: dev, Name: "localdev", Path: path}},
			WithFileMode(0o644),
			WithDirMode(0o755),
			nil, // a nil option is ignored rather than panicking
		))

		test.FileMode(t, path, 0o644)
		test.DirMode(t, filepath.Dir(path), os.ModeDir|0o755)
	})

	t.Run("an environment's own modes win over the call's, for its file alone", func(t *testing.T) {
		t.Parallel()

		dev, prod := sampleRenderConfigs()
		dir := t.TempDir()
		devPath := filepath.Join(dir, "localdev", "config.json")
		prodPath := filepath.Join(dir, "production", "config.json")

		must.NoError(t, RenderJSONFiles(t.Context(),
			[]Environment[renderConfig]{
				{Config: dev, Name: "localdev", Path: devPath, Options: []RenderOption{
					WithFileMode(0o600),
					nil, // ignored here as it is for the call
					WithDirMode(0o700),
				}},
				{Config: prod, Name: "production", Path: prodPath},
			},
			WithFileMode(0o644),
			WithDirMode(0o755),
		))

		test.FileMode(t, devPath, 0o600)
		test.DirMode(t, filepath.Dir(devPath), os.ModeDir|0o700)
		test.FileMode(t, prodPath, 0o644)
		test.DirMode(t, filepath.Dir(prodPath), os.ModeDir|0o755)
	})
}

func TestRenderJSONFiles_ReplacesTheFile(t *testing.T) {
	t.Parallel()

	t.Run("a re-render leaves an existing file at the requested mode", func(t *testing.T) {
		t.Parallel()

		dev, _ := sampleRenderConfigs()
		path := filepath.Join(t.TempDir(), "config.json")
		must.NoError(t, os.WriteFile(path, []byte("{}"), 0o600))
		must.NoError(t, os.Chmod(path, 0o644))

		must.NoError(t, RenderJSONFiles(t.Context(), []Environment[renderConfig]{{Config: dev, Name: "localdev", Path: path}}))
		test.FileMode(t, path, 0o600)

		must.NoError(t, RenderJSONFiles(t.Context(), []Environment[renderConfig]{{Config: dev, Name: "localdev", Path: path}}, WithFileMode(0o640)))
		test.FileMode(t, path, 0o640)
	})

	t.Run("renames a new file into place rather than writing into the old one", func(t *testing.T) {
		t.Parallel()

		dev, _ := sampleRenderConfigs()
		dir := t.TempDir()
		path := filepath.Join(dir, "config.json")
		must.NoError(t, os.WriteFile(path, []byte("old"), 0o600))

		// A second name for the old file. A write in place would change what it
		// reads, and a rename leaves it alone: it is how a reader holding the
		// old file open sees it, whole, rather than a truncated new one.
		reader := filepath.Join(dir, "held-open")
		must.NoError(t, os.Link(path, reader))

		before, err := os.Stat(path)
		must.NoError(t, err)

		must.NoError(t, RenderJSONFiles(t.Context(), []Environment[renderConfig]{{Config: dev, Name: "localdev", Path: path}}))

		after, err := os.Stat(path)
		must.NoError(t, err)
		test.False(t, os.SameFile(before, after), test.Sprint("the rendered path is still the old file"))

		old, err := os.ReadFile(reader)
		must.NoError(t, err)
		test.EqOp(t, "old", string(old))

		loaded, err := LoadFromJSONFile[renderConfig](t.Context(), path)
		must.NoError(t, err)
		test.Eq(t, dev, loaded)

		entries, err := os.ReadDir(dir)
		must.NoError(t, err)
		test.SliceLen(t, 2, entries, test.Sprint("a temporary file was left behind"))
	})

	t.Run("keeps a symbolic link, replacing its target", func(t *testing.T) {
		t.Parallel()

		dev, _ := sampleRenderConfigs()
		dir := t.TempDir()
		target := filepath.Join(dir, "target.json")
		link := filepath.Join(dir, "config.json")
		must.NoError(t, os.WriteFile(target, []byte("{}"), 0o600))
		must.NoError(t, os.Symlink(target, link))

		must.NoError(t, RenderJSONFiles(t.Context(), []Environment[renderConfig]{{Config: dev, Name: "localdev", Path: link}}))

		info, err := os.Lstat(link)
		must.NoError(t, err)
		test.True(t, info.Mode()&os.ModeSymlink != 0, test.Sprint("the link was replaced by a file"))

		loaded, err := LoadFromJSONFile[renderConfig](t.Context(), target)
		must.NoError(t, err)
		test.Eq(t, dev, loaded)
	})

	t.Run("keeps a symbolic link whose target does not exist yet, creating the target", func(t *testing.T) {
		t.Parallel()

		dev, _ := sampleRenderConfigs()
		dir := t.TempDir()
		must.NoError(t, os.Mkdir(filepath.Join(dir, "generated"), 0o750))

		// Relative, and through a second link, so the chain is followed hop by
		// hop and each relative target is read against its own link's directory.
		link := filepath.Join(dir, "config.json")
		middle := filepath.Join(dir, "generated", "current.json")
		target := filepath.Join(dir, "generated", "target.json")
		must.NoError(t, os.Symlink("target.json", middle))
		must.NoError(t, os.Symlink(filepath.Join("generated", "current.json"), link))

		must.NoError(t, RenderJSONFiles(t.Context(), []Environment[renderConfig]{{Config: dev, Name: "localdev", Path: link}}))

		for _, l := range []string{link, middle} {
			info, err := os.Lstat(l)
			must.NoError(t, err)
			test.True(t, info.Mode()&os.ModeSymlink != 0, test.Sprintf("%s was replaced by a file", l))
		}

		test.FileMode(t, target, 0o600)

		loaded, err := LoadFromJSONFile[renderConfig](t.Context(), link)
		must.NoError(t, err)
		test.Eq(t, dev, loaded)
	})

	t.Run("reports a symbolic link loop rather than following it forever", func(t *testing.T) {
		t.Parallel()

		dev, _ := sampleRenderConfigs()
		dir := t.TempDir()
		a, b := filepath.Join(dir, "a.json"), filepath.Join(dir, "b.json")
		must.NoError(t, os.Symlink(b, a))
		must.NoError(t, os.Symlink(a, b))

		err := RenderJSONFiles(t.Context(), []Environment[renderConfig]{{Config: dev, Name: "localdev", Path: a}})
		must.Error(t, err)
		test.StrContains(t, err.Error(), "too many levels of symbolic links")
	})
}

func TestRenderJSONFiles_WriteErrors(t *testing.T) {
	t.Parallel()

	t.Run("parent directory cannot be created", func(t *testing.T) {
		t.Parallel()

		dev, _ := sampleRenderConfigs()
		dir := t.TempDir()

		// A regular file where a directory needs to be makes MkdirAll fail.
		blocker := filepath.Join(dir, "blocker")
		must.NoError(t, os.WriteFile(blocker, []byte("x"), 0o600))

		err := RenderJSONFiles(t.Context(), []Environment[renderConfig]{
			{Config: dev, Name: "localdev", Path: filepath.Join(blocker, "config.json")},
		})
		must.Error(t, err)
		test.StrContains(t, err.Error(), "creating directory for localdev config")
	})

	t.Run("file cannot be written", func(t *testing.T) {
		t.Parallel()

		dev, _ := sampleRenderConfigs()
		dir := t.TempDir()

		// The path names an existing directory, so the write itself fails after
		// MkdirAll has happily confirmed the parent exists.
		target := filepath.Join(dir, "config.json")
		must.NoError(t, os.Mkdir(target, 0o750))

		err := RenderJSONFiles(t.Context(), []Environment[renderConfig]{
			{Config: dev, Name: "localdev", Path: target},
		})
		must.Error(t, err)
		test.StrContains(t, err.Error(), "writing localdev config")

		// The temporary file the failed rename left is removed.
		entries, readErr := os.ReadDir(dir)
		must.NoError(t, readErr)
		test.SliceLen(t, 1, entries)
	})
}

func TestRenderYAMLFiles_ValidationError(t *testing.T) {
	t.Parallel()

	path := filepath.Join(t.TempDir(), "config.yaml")

	err := RenderYAMLFiles(t.Context(), []Environment[validatableConfig]{
		{Config: &validatableConfig{}, Name: "localdev", Path: path},
	})
	must.Error(t, err)
	test.FileNotExists(t, path)
}
