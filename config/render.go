package config

import (
	"bytes"
	"context"
	"encoding/json"
	"io/fs"
	"os"
	"path/filepath"
	"slices"

	"github.com/primandproper/primitives-go/v3/encoding"
	"github.com/primandproper/primitives-go/v3/errors"
)

const (
	// jsonIndent is the indentation the JSON renderer uses. It is fixed rather
	// than an option because the output's whole purpose is to be checked in and
	// read in a diff, and a file whose indentation depends on which call site
	// last rendered it produces a diff that is all whitespace.
	jsonIndent = "\t"

	// defaultRenderFileMode is the mode a rendered file is written with. It is
	// owner-only because that is the safe thing to write a file as; a repo
	// checking these in and expecting other users to read them wants
	// WithFileMode(0o644). Every render replaces the file, so the mode holds
	// on a re-render as well as the first.
	defaultRenderFileMode fs.FileMode = 0o600

	// defaultRenderDirMode is the mode any parent directory is created with.
	defaultRenderDirMode fs.FileMode = 0o750
)

// Environment pairs one named configuration object with the path it renders to.
// It is the unit the render functions operate on: the Config is built in Go, so
// the file on disk is a projection of a real, compiled, validated object rather
// than hand-maintained text that drifts from the struct it is decoded into.
type Environment[T any] struct {
	// Config is this environment's configuration object. It must not be nil.
	Config *T

	// Name labels the environment in error messages (e.g. "localdev"). It must
	// not be empty — every failure the render functions report names the
	// environment it came from, and an unnamed one makes those unreadable.
	Name string

	// Path is where the rendered file is written. Parent directories are
	// created as needed. It must not be empty, and no two environments in one
	// call may resolve to the same path.
	Path string

	// Options apply to this environment's file alone, after the ones given to
	// the render function, so they win where the two disagree. A nil option is
	// ignored.
	Options []RenderOption
}

// RenderOption configures how the render functions write their files. Given to
// a render function it applies to every file in the call; given in an
// Environment's Options it applies to that environment's file alone, and wins
// over the call's.
//
// It is deliberately not Option. Option configures the environment-variable
// overlay the loaders apply on the way in, and neither WithPrefix nor WithOnSet
// means anything on the way out; sharing the type would buy symmetry at the
// price of accepting two options and silently ignoring them.
type RenderOption func(*renderOptions)

type renderOptions struct {
	dirMode       fs.FileMode
	fileMode      fs.FileMode
	revealSecrets bool
}

// WithFileMode sets the mode rendered files are written with, overriding the
// owner-only default. It applies to a file that already exists too: a render
// replaces the file rather than writing into it.
func WithFileMode(mode fs.FileMode) RenderOption {
	return func(o *renderOptions) { o.fileMode = mode }
}

// WithSecretsRevealed writes every Secret's value into the rendered file, where
// by default each is left out. It is for the caller rendering to somewhere that
// is meant to hold credentials — a secret store, a sealed file — and it is an
// option rather than a default because the default output is a file the
// package doc expects to be checked in.
//
// Given to a render function, it reveals the secrets of every environment in
// the call. To reveal only some, put it in the Options of those environments
// instead: there is no option that turns revealing off again.
//
// Nothing else changes: a revealed Secret is written under the same key, and
// read back by the same LoadFrom* function, as an unrevealed one would be.
func WithSecretsRevealed() RenderOption {
	return func(o *renderOptions) { o.revealSecrets = true }
}

// WithDirMode sets the mode parent directories are created with, overriding the
// owner-and-group default. A directory that already exists keeps its mode, so
// where two environments in one call share a directory neither has created yet,
// the first one's mode is the one it gets.
func WithDirMode(mode fs.FileMode) RenderOption {
	return func(o *renderOptions) { o.dirMode = mode }
}

func newRenderOptions(opts ...RenderOption) *renderOptions {
	o := &renderOptions{
		dirMode:  defaultRenderDirMode,
		fileMode: defaultRenderFileMode,
	}

	for _, opt := range opts {
		if opt != nil {
			opt(o)
		}
	}

	return o
}

// RenderJSONFiles writes each environment's Config to its Path as indented
// JSON, and is the inverse of LoadFromJSONFile: what it writes, that function
// reads back into an equal *T. A field carrying an envDefault comes back as
// the default only if the file leaves it out — rendered at its zero value
// under omitempty, say.
//
// Nothing is written until every environment has been validated and marshaled,
// so a config that fails either fails the whole call rather than landing a
// broken file next to updated ones. Validation goes through Validate, which is
// a no-op for a T that does not implement ozzo-validation's
// ValidatableWithContext: there is a compiler behind the file regardless, but
// only a validatable T gets the second guarantee.
//
// The output is stable across runs — struct fields render in declaration order
// and encoding/json sorts map keys — and ends in exactly one newline.
//
// Every Secret in the config is left out of the file, key and all, unless
// WithSecretsRevealed asks for it. The secret is expected to arrive the way
// LoadFrom* layers it in: from the environment.
//
// Each file is replaced rather than written into: the content goes to a
// temporary file in the same directory, with the requested mode, is synced,
// and is renamed over the path. A reader sees the old file or the new one,
// never part of either, and an existing file ends up with the requested mode
// rather than keeping its own. A path that is a symbolic link has its target
// replaced, and stays a link.
func RenderJSONFiles[T any](ctx context.Context, envs []Environment[T], opts ...RenderOption) error {
	return render(ctx, envs, encoding.ContentTypeJSON, opts...)
}

// RenderTOMLFiles behaves like RenderJSONFiles but writes TOML, inverting
// LoadFromTOMLFile. Fields render under their `toml:` tag.
func RenderTOMLFiles[T any](ctx context.Context, envs []Environment[T], opts ...RenderOption) error {
	return render(ctx, envs, encoding.ContentTypeTOML, opts...)
}

// RenderYAMLFiles behaves like RenderJSONFiles but writes YAML, inverting
// LoadFromYAMLFile. Fields render under their `yaml:` tag.
func RenderYAMLFiles[T any](ctx context.Context, envs []Environment[T], opts ...RenderOption) error {
	return render(ctx, envs, encoding.ContentTypeYAML, opts...)
}

// render is the body all three renderers share, in three passes: check the
// environments, validate and marshal every one of them, and only then touch the
// disk.
//
// The passes are what makes the guarantee worth having. A single loop that
// validated, marshaled, and wrote one environment at a time would leave the
// first two files updated and the third stale the moment the third config is
// invalid, which is the failure this exists to prevent. Writing is still not
// atomic across files — nothing short of a staging directory would make it so —
// but by the time the first byte is written the only errors left are the disk's.
//
// The marshal goes through encoding for the same reason loadFile's decode does:
// one dispatch for every format this module reads or writes, so a renderer and
// its loader cannot drift a marshaler apart.
func render[T any](ctx context.Context, envs []Environment[T], ct encoding.ContentType, opts ...RenderOption) error {
	if len(envs) == 0 {
		return errors.Wrap(errors.ErrEmptyInputProvided, "no environments to render")
	}

	namesByPath := make(map[string]string, len(envs))
	for i := range envs {
		env := &envs[i]

		switch {
		case env.Name == "":
			return errors.Wrapf(errors.ErrEmptyInputParameter, "environment at index %d has no name", i)
		case env.Path == "":
			return errors.Wrapf(errors.ErrEmptyInputParameter, "environment %q has no path", env.Name)
		case env.Config == nil:
			return errors.Wrapf(errors.ErrNilInputParameter, "environment %q has no config", env.Name)
		}

		cleaned := filepath.Clean(env.Path)
		if other, ok := namesByPath[cleaned]; ok {
			return errors.Newf("environments %q and %q both render to %q", other, env.Name, cleaned)
		}

		namesByPath[cleaned] = env.Name
	}

	encoder := encoding.NewClientEncoder(ct)

	resolved := make([]*renderOptions, len(envs))
	rendered := make([][]byte, len(envs))
	for i := range envs {
		env := &envs[i]
		resolved[i] = newRenderOptions(slices.Concat(opts, env.Options)...)

		if err := Validate(ctx, env.Config); err != nil {
			return errors.Wrapf(err, "environment %q", env.Name)
		}

		value, err := secretsHandled(env.Config, resolved[i].revealSecrets)
		if err != nil {
			return errors.Wrapf(err, "rendering %s config", env.Name)
		}

		data, err := encoder.Marshal(ctx, value)
		if err != nil {
			return errors.Wrapf(err, "marshaling %s config", env.Name)
		}

		if ct == encoding.ContentTypeJSON {
			// encoding marshals to the most compact form every content type has,
			// which is the right answer for a wire payload and the wrong one for a
			// file a human reviews. Re-indenting here rather than reaching for
			// json.MarshalIndent keeps the bytes the same ones encoding produced.
			var indented bytes.Buffer
			if err = json.Indent(&indented, data, "", jsonIndent); err != nil {
				return errors.Wrapf(err, "indenting %s config", env.Name)
			}

			data = indented.Bytes()
		}

		// TOML and YAML marshalers already end in a newline and JSON does not, so
		// normalize rather than append: exactly one, whatever the format.
		rendered[i] = append(bytes.TrimRight(data, "\n"), '\n')
	}

	for i := range envs {
		env := &envs[i]

		if err := os.MkdirAll(filepath.Dir(env.Path), resolved[i].dirMode); err != nil {
			return errors.Wrapf(err, "creating directory for %s config", env.Name)
		}

		if err := replaceFile(env.Path, rendered[i], resolved[i].fileMode); err != nil {
			return errors.Wrapf(err, "writing %s config", env.Name)
		}
	}

	return nil
}

// secretsHandled returns what render marshals for cfg: cfg with every Secret
// removed, or with every Secret turned into its value.
//
// Removing them is what keeps a TOML file free of empty secret keys; JSON and
// YAML would leave them out regardless, through the tags every Secret field in
// this module carries. A config shape the projection cannot rebuild is then
// marshaled as it is, which is still safe: a Secret marshals as the empty
// string whatever holds it. Revealing has no such fallback, and a shape it
// cannot rebuild is an error rather than a file missing the secrets it was
// asked for.
func secretsHandled(cfg any, reveal bool) (any, error) {
	if reveal {
		return projectSecrets(cfg, revealSecrets)
	}

	projected, err := projectSecrets(cfg, omitSecrets)
	if err != nil {
		return cfg, nil //nolint:nilerr // the unprojected config withholds its secrets too; see above
	}

	return projected, nil
}

// replaceFile writes data to path by way of a temporary file in the same
// directory, which is synced and then renamed over path. A rename within a
// directory is atomic, so a reader opening path sees the old content or the
// new, never a partial write; and the temporary file is created by this
// function, so it carries mode whether or not path already existed.
//
// A path that is a symbolic link has its target replaced, so the link is
// kept, as writing through it would have kept it. That holds for a link whose
// target does not exist yet, too: the target is created, as a write through
// the link would have created it.
func replaceFile(path string, data []byte, mode fs.FileMode) (err error) {
	path, err = linkTarget(path)
	if err != nil {
		return errors.Wrap(err, "resolving symbolic link")
	}

	tmp, err := os.CreateTemp(filepath.Dir(path), "."+filepath.Base(path)+".*.tmp")
	if err != nil {
		return errors.Wrap(err, "creating temporary file")
	}

	tmpPath := tmp.Name()

	defer func() {
		if err != nil {
			// The rename did not happen, so the temporary file is ours to remove.
			_ = tmp.Close()        //nolint:errcheck // already failing; the first error is the one reported
			_ = os.Remove(tmpPath) //nolint:errcheck // already failing; the first error is the one reported
		}
	}()

	if err = tmp.Chmod(mode); err != nil {
		return errors.Wrap(err, "setting file mode")
	}

	if _, err = tmp.Write(data); err != nil {
		return errors.Wrap(err, "writing temporary file")
	}

	if err = tmp.Sync(); err != nil {
		return errors.Wrap(err, "syncing temporary file")
	}

	if err = tmp.Close(); err != nil {
		return errors.Wrap(err, "closing temporary file")
	}

	if err = os.Rename(tmpPath, path); err != nil {
		return errors.Wrap(err, "replacing file")
	}

	return nil
}

// maxLinkHops bounds how many symbolic links linkTarget follows before it
// reports a loop, matching what Linux allows a path lookup.
const maxLinkHops = 40

// linkTarget follows path through any chain of symbolic links and returns the
// path at the end of the chain, whether or not anything exists there yet.
//
// A rename over a link replaces the link, so replaceFile has to rename onto
// the end of the chain to keep the link. filepath.EvalSymlinks will not do:
// it fails on a link whose target is missing, and a render through a link
// to a file not yet rendered is exactly that.
func linkTarget(path string) (string, error) {
	current := path

	for range maxLinkHops {
		info, err := os.Lstat(current)
		if errors.Is(err, fs.ErrNotExist) {
			return current, nil
		}

		if err != nil {
			return "", err
		}

		if info.Mode()&fs.ModeSymlink == 0 {
			return current, nil
		}

		target, err := os.Readlink(current)
		if err != nil {
			return "", err
		}

		if !filepath.IsAbs(target) {
			target = filepath.Join(filepath.Dir(current), target)
		}

		current = target
	}

	return "", errors.Newf("%s: too many levels of symbolic links", path)
}
