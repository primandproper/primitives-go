package config

import (
	"context"
	stderrors "errors"
	"maps"
	"os"
	"path/filepath"

	"github.com/primandproper/primitives-go/v3/encoding"
	"github.com/primandproper/primitives-go/v3/errors"

	"github.com/caarlos0/env/v11"
	validation "github.com/go-ozzo/ozzo-validation/v4"
	"github.com/joho/godotenv"
)

// LoadFromEnvironment builds a *T populated entirely from environment variables.
func LoadFromEnvironment[T any](opts ...Option) (*T, error) {
	cfg := new(T)
	if err := ApplyEnvironmentVariables(cfg, opts...); err != nil {
		return nil, err
	}

	return cfg, nil
}

// LoadFromJSONFile decodes the JSON file at path into a *T, then overlays
// environment variables on top of it. A set env var takes precedence over the
// file, and the file over an envDefault: the defaults are applied to a zero *T
// first, the file is decoded over them, and the variables that are set are
// applied last. A field the file leaves out gets its default.
//
// WithOnSet reports from the first of those steps, so a default the file then
// replaces is still reported as applied.
//
// The error for a value that could not be read names its key by the full path,
// "db.wait" or "servers.0.wait", including when a type's own UnmarshalJSON or
// UnmarshalText refused it. It names the first such value in the file. Two cases
// name only the values encoding/json itself refuses: a build with
// GOEXPERIMENT=nojsonv2, and a file with something before the bad value that only
// encoding/json/v2 rejects, such as a struct with a json tag on an unexported field.
func LoadFromJSONFile[T any](ctx context.Context, path string, opts ...Option) (*T, error) {
	return loadFile[T](ctx, path, encoding.ContentTypeJSON, opts...)
}

// LoadFromTOMLFile behaves like LoadFromJSONFile but decodes a TOML file. TOML
// keys map to struct fields by their `toml:` tag, falling back to a
// case-insensitive field-name match.
func LoadFromTOMLFile[T any](ctx context.Context, path string, opts ...Option) (*T, error) {
	return loadFile[T](ctx, path, encoding.ContentTypeTOML, opts...)
}

// LoadFromYAMLFile behaves like LoadFromJSONFile but decodes a YAML file. YAML
// keys map to struct fields by their `yaml:` tag, falling back to the
// lower-cased field name.
func LoadFromYAMLFile[T any](ctx context.Context, path string, opts ...Option) (*T, error) {
	return loadFile[T](ctx, path, encoding.ContentTypeYAML, opts...)
}

// loadFile reads the file at path and layers the defaults, the file and the
// set variables into a fresh *T, lowest first. Both environment passes read one
// snapshot, so a `,unset` the first applies cannot hide a variable from the
// second.
//
// The decode goes through encoding rather than through the three unmarshalers
// directly, so that a config file and everything else this module reads off a
// wire are parsed by one dispatch. The alternative was three format-specific
// imports here and three more anywhere else the same question came up, drifting
// a decoder at a time — this package's job is where a config comes from, not
// what JSON means.
func loadFile[T any](ctx context.Context, path string, ct encoding.ContentType, opts ...Option) (*T, error) {
	contents, err := os.ReadFile(path)
	if err != nil {
		return nil, errors.Wrapf(err, "reading config file %q", path)
	}

	o := newOptions(opts...)
	environment := env.ToMap(os.Environ())

	if err = checkFile[T](ctx, o, contents, ct, environment); err != nil {
		return nil, errors.Wrapf(err, "loading %s config file %q", ct, path)
	}

	cfg := new(T)
	if err = applyEnvironment(cfg, o, environment); err != nil {
		return nil, err
	}

	if err = decodeFile(ctx, contents, ct, cfg); err != nil {
		return nil, errors.Wrapf(err, "decoding %s config file %q", ct, path)
	}

	if err = applySetVariables(cfg, o, environment); err != nil {
		return nil, err
	}

	return cfg, nil
}

// decodeFile decodes contents into cfg.
func decodeFile[T any](ctx context.Context, contents []byte, ct encoding.ContentType, cfg *T) error {
	err := encoding.NewClientEncoder(ct).Unmarshal(ctx, contents, cfg)

	// YAML and TOML say where in the file they were.
	if err != nil && ct == encoding.ContentTypeJSON {
		err = nameJSONKey(err, contents, new(T))
	}

	return err
}

// LoadFromDotEnvFile builds a *T from the .env file at path and the process
// environment together. A variable set in the process takes precedence over the
// file, even when it is set to the empty string.
//
// The process environment is not modified: the file's values reach the returned
// config and nothing else, neither os.Getenv nor a child process.
func LoadFromDotEnvFile[T any](path string, opts ...Option) (*T, error) {
	environment, err := godotenv.Read(path)
	if err != nil {
		return nil, errors.Wrapf(err, "loading .env file %q", path)
	}

	maps.Copy(environment, env.ToMap(os.Environ()))

	o := newOptions(opts...)
	cfg := new(T)

	if err = checkEnvironment(cfg, o, environment); err != nil {
		return nil, errors.Wrapf(err, "loading .env file %q", path)
	}

	if err = applyEnvironment(cfg, o, environment); err != nil {
		return nil, err
	}

	return cfg, nil
}

// ResolveDotEnvPath joins baseDir and filename and returns the result if that
// file exists. A missing file yields "" (and a nil error) so callers can treat
// "no .env present" as "skip loading" rather than a failure; any other stat
// error is returned.
func ResolveDotEnvPath(baseDir, filename string) (string, error) {
	path := filepath.Join(baseDir, filename)

	switch _, err := os.Stat(path); {
	case err == nil:
		return path, nil
	case stderrors.Is(err, os.ErrNotExist):
		return "", nil
	default:
		return "", errors.Wrapf(err, "checking for .env file %q", path)
	}
}

// Validate runs cfg's context-aware validation if cfg implements
// ozzo-validation's ValidatableWithContext; otherwise it is a no-op. It is a
// convenience for validating a freshly loaded config, particularly one built
// solely from the environment where there is no file baseline to fall back on.
func Validate(ctx context.Context, cfg any) error {
	if v, ok := cfg.(validation.ValidatableWithContext); ok {
		if err := v.ValidateWithContext(ctx); err != nil {
			return errors.Wrap(err, "validating config")
		}
	}

	return nil
}
