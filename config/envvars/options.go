package envvars

import (
	"context"
	"go/token"
	"io"
	"log"
	"maps"
	"os"
	"path/filepath"
	"slices"
	"strings"

	"github.com/primandproper/primitives-go/v3/errors"
	reflast "github.com/primandproper/primitives-go/v3/reflection/ast"
)

// Options configures Collect and Generate.
//
// Exactly one of UnionKey and Roots names the configuration structs to walk.
// Both are written as "<package>.<TypeName>", where <package> is the
// module-relative directory the type is declared in ("internal/config") for a
// type in Dir's own module, and the full import path
// ("github.com/example/dep/config") for one in a dependency.
type Options struct {
	// DependencyDirs maps a module's import path to the directory holding its
	// source. It is for callers that already know where a module's source is —
	// a vendored tree, a checkout under test — and is honored whether or not
	// the module's path matches a Dependencies prefix.
	DependencyDirs map[string]string

	// Dir is the root of the module whose configuration structs are read: the
	// directory holding its go.mod. It defaults to the working directory.
	Dir string

	// Prefix is prepended to every derived variable name, and is the same
	// prefix the loader is given via config.WithPrefix. It does not appear in
	// the generated constant's identifier, only in its value.
	Prefix string

	// UnionKey names the generic type constraint whose members are the loadable
	// configuration structs, e.g. "internal/config.configurations". Prefer it to
	// Roots: it is what makes the output complete by construction.
	UnionKey string

	// OutputPath is the file Generate writes, resolved against Dir unless it is
	// absolute. Collect ignores it.
	OutputPath string

	// Package is the package clause of the generated file. It defaults to the
	// name of the directory OutputPath sits in. Collect ignores it.
	Package string

	// Roots names the configuration structs to walk directly. Give this only
	// when there is no constraint to derive them from; unlike UnionKey it goes
	// stale silently, which is the failure this package exists to remove.
	Roots []string

	// Defaults are values of the configuration structs being walked, usually
	// their zero values, from which the defaults the generated documentation
	// states are read. Pass them from the generator's main package, which can
	// import the configuration package it describes even though this package
	// cannot:
	//
	//	Defaults: []any{config.APIServiceConfig{}, config.WorkerConfig{}},
	//
	// A default declared in an `envDefault:` tag is read from the source and
	// needs nothing here. A default applied by a WithDefaults method — which is
	// how this module's own configuration structs declare every one of theirs —
	// is code, and the only way to learn it is to run it: each value is walked,
	// every struct along the way that has a `WithDefaults() T` method is
	// replaced by what it returns, a nil pointer to a struct is walked as that
	// struct's zero value, and every field left non-zero is stated as that
	// field's default. A value is matched to a configuration struct by its type
	// name. Without them, only tag defaults are stated.
	Defaults []any

	// Dependencies bounds which dependency modules are parsed alongside Dir's
	// own source, as module path prefixes ("github.com/primandproper/platform-go").
	// Most of a service's configuration is usually assembled out of structs
	// declared by a library, and a field whose type this package cannot find is
	// a field whose variables go missing — so a prefix that matches no module in
	// the graph is an error rather than an empty result.
	//
	// Modules are located from Dir's vendor directory when it has one, and from
	// `go list -m all` otherwise.
	Dependencies []string
}

// applyDefaults fills in what Collect can decide for itself, and reports what
// it cannot proceed without.
func (o *Options) applyDefaults() error {
	if o.Dir == "" {
		o.Dir = "."
	}

	switch {
	case o.UnionKey == "" && len(o.Roots) == 0:
		return errors.New("one of UnionKey or Roots is required to know which configuration structs to walk")
	case o.UnionKey != "" && len(o.Roots) > 0:
		return errors.New("only one of UnionKey or Roots may be given")
	}

	return nil
}

// applyGenerationDefaults fills in the defaults Generate needs on top of the
// ones Collect needs.
func (o *Options) applyGenerationDefaults() error {
	if err := o.applyDefaults(); err != nil {
		return err
	}

	if o.OutputPath == "" {
		return errors.New("OutputPath is required")
	}

	if o.Package == "" {
		o.Package = filepath.Base(filepath.Dir(o.outputPath()))
	}

	if !token.IsIdentifier(o.Package) || token.Lookup(o.Package).IsKeyword() {
		return errors.Newf("package name %q derived for the generated file is not a valid Go identifier", o.Package)
	}

	return nil
}

// outputPath resolves OutputPath against Dir.
func (o *Options) outputPath() string {
	if filepath.IsAbs(o.OutputPath) {
		return o.OutputPath
	}

	return filepath.Join(o.Dir, o.OutputPath)
}

// dependencyDirs returns the source directory of every dependency module to
// parse, keyed by import path. DependencyDirs wins over anything discovered,
// so a caller can point this package at a checkout it would not otherwise find.
func (o *Options) dependencyDirs(ctx context.Context) (map[string]string, error) {
	dirs := make(map[string]string, len(o.DependencyDirs))
	maps.Copy(dirs, o.DependencyDirs)

	if len(o.Dependencies) == 0 {
		return dirs, nil
	}

	discovered, err := reflast.ModuleDirs(ctx, o.Dir)
	if err != nil {
		return nil, err
	}

	var skipped []string

	for importPath, dir := range discovered {
		if !matchesAny(importPath, o.Dependencies) {
			if _, given := dirs[importPath]; !given {
				skipped = append(skipped, importPath)
			}

			continue
		}

		if _, given := dirs[importPath]; !given {
			dirs[importPath] = dir
		}
	}

	warnSkipped(skipped)

	for _, prefix := range o.Dependencies {
		if !anyMatches(dirs, prefix) {
			return nil, errors.Newf("no module whose path begins with %q was found for %q; it is required by Dependencies", prefix, o.Dir)
		}
	}

	return dirs, nil
}

// warnSkipped names the modules that were discovered and then dropped by the
// Dependencies allowlist.
//
// Dependencies bounds what is parsed, and a module outside it is walked past in
// silence — which is the right behavior and the wrong report. A config struct
// embedded from an unparsed module contributes none of its variables, and the
// run still exits zero having written a smaller file that looks plausible. The
// failure is a key that quietly stops being documented, and the only signal is
// a constant count nobody has a baseline for.
//
// It names every dropped module rather than guessing which ones mattered,
// because whether a dropped module held config is exactly what this function
// could not parse in order to find out. A caller who meant to drop them reads
// one line and moves on; a caller who split a module in two and forgot to widen
// the list reads the name of the half that went missing.
//
// Stderr rather than a logger, because this runs from go:generate, which is
// where a build-time warning is already expected to appear.
func warnSkipped(skipped []string) {
	writeSkippedWarning(os.Stderr, skipped)
}

// writeSkippedWarning is warnSkipped with the destination supplied, so the
// wording is a test's to assert rather than something only a human notices.
func writeSkippedWarning(w io.Writer, skipped []string) {
	if len(skipped) == 0 {
		return
	}

	slices.Sort(skipped)

	// A log.Logger rather than fmt.Fprintf, because the write is advisory and a
	// failed one has nowhere better to be reported — and Printf returns nothing
	// to discard, which is the difference between that being a decision and
	// being an unchecked error the linter is right about. No flags, because a
	// warning from a build-time generator wants to read like the tool talking
	// rather than like a log line.
	out := log.New(w, "envvars: ", 0)

	out.Printf("%d module(s) discovered and not parsed, because Dependencies does not match them: %s",
		len(skipped), strings.Join(skipped, ", "))
	out.Printf("any config struct reachable from a root but declared in one of these contributes no variables")
}

func matchesAny(importPath string, prefixes []string) bool {
	for _, prefix := range prefixes {
		if strings.HasPrefix(importPath, prefix) {
			return true
		}
	}

	return false
}

func anyMatches(dirs map[string]string, prefix string) bool {
	for importPath := range dirs {
		if strings.HasPrefix(importPath, prefix) {
			return true
		}
	}

	return false
}
