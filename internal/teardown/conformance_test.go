package teardown_test

import (
	"go/token"
	"go/types"
	"path/filepath"
	"strings"
	"testing"

	"github.com/shoenig/test"
	"github.com/shoenig/test/must"
	"golang.org/x/tools/go/packages"
)

const doPath = "github.com/samber/do/v2"

// TestEveryProvidedTypeWithACloseHasAShutdown finds every do.Provide in the
// module and checks the types it can put in a container: the registered type, or
// for an interface, every type in the module that implements it. do shuts down
// the value it holds rather than the interface it was registered under, so the
// implementations are what have to have the method.
func TestEveryProvidedTypeWithACloseHasAShutdown(t *testing.T) {
	t.Parallel()

	pkgs := loadModule(t)

	var registrations, closers int
	checked := map[*types.TypeName]bool{}

	for _, provided := range providedTypes(pkgs) {
		registrations++

		for _, held := range heldTypes(provided.typ, pkgs) {
			name := typeName(held)
			if name == nil || checked[name] || !hasMethod(held, "Close") {
				continue
			}
			checked[name] = true
			closers++

			test.True(t, hasShutdown(held), test.Sprintf(
				"%s has a Close but no Shutdown(context.Context) error, and is provided at %s: a do container would never release it",
				types.TypeString(held, nil), provided.pos))
		}
	}

	// Guards against a check that finds nothing and so passes.
	test.Greater(t, 40, registrations)
	test.Greater(t, 25, closers)
}

// loadModule type-checks every package in the module, without its tests.
func loadModule(t *testing.T) []*packages.Package {
	t.Helper()

	pkgs, err := packages.Load(&packages.Config{
		Context: t.Context(),
		Dir:     filepath.Join("..", ".."),
		Mode: packages.NeedName | packages.NeedFiles | packages.NeedCompiledGoFiles | packages.NeedImports |
			packages.NeedTypes | packages.NeedSyntax | packages.NeedTypesInfo,
	}, "./...")
	must.NoError(t, err)

	for _, pkg := range pkgs {
		for i := range pkg.Errors {
			t.Errorf("loading %s: %v", pkg.PkgPath, pkg.Errors[i])
		}
	}

	return pkgs
}

type providedType struct {
	typ types.Type
	pos token.Position
}

// providedTypes returns the type argument of every do.Provide call, whether it
// was written out or inferred.
func providedTypes(pkgs []*packages.Package) []providedType {
	var provided []providedType

	for _, pkg := range pkgs {
		for ident, instance := range pkg.TypesInfo.Instances {
			fn, ok := pkg.TypesInfo.Uses[ident].(*types.Func)
			if !ok || fn.Pkg() == nil || fn.Pkg().Path() != doPath || !strings.HasPrefix(fn.Name(), "Provide") {
				continue
			}

			// A value handed over ready-made belongs to whoever made it.
			if strings.HasSuffix(fn.Name(), "Value") {
				continue
			}

			provided = append(provided, providedType{
				typ: instance.TypeArgs.At(0),
				pos: pkg.Fset.Position(ident.Pos()),
			})
		}
	}

	return provided
}

// heldTypes returns the types of value a registration of provided can hold.
func heldTypes(provided types.Type, pkgs []*packages.Package) []types.Type {
	iface, ok := provided.Underlying().(*types.Interface)
	if !ok {
		return []types.Type{provided}
	}

	var args []types.Type
	if named, isNamed := types.Unalias(provided).(*types.Named); isNamed {
		for arg := range named.TypeArgs().Types() {
			args = append(args, arg)
		}
	}

	var held []types.Type

	for _, pkg := range pkgs {
		// Mocks and the conformance suites' doubles are for tests, which do not
		// leave them in a container.
		if strings.HasSuffix(pkg.PkgPath, "/mock") || strings.HasSuffix(pkg.PkgPath, "test") {
			continue
		}

		// Definitions rather than the package scope, which a type declared in a
		// function is not in.
		for _, object := range pkg.TypesInfo.Defs {
			name, isType := object.(*types.TypeName)
			if !isType || name.IsAlias() {
				continue
			}

			named, isNamed := name.Type().(*types.Named)
			if !isNamed || types.IsInterface(named) {
				continue
			}

			var candidate types.Type = named
			if named.TypeParams().Len() > 0 {
				// A generic implementation of a generic interface shares its
				// type arguments; there is nothing else here to instantiate with.
				if named.TypeParams().Len() != len(args) {
					continue
				}

				instance, err := types.Instantiate(nil, named, args, false)
				if err != nil {
					continue
				}
				candidate = instance
			}

			if pointer := types.NewPointer(candidate); types.Implements(pointer, iface) {
				held = append(held, pointer)
			}
		}
	}

	return held
}

func typeName(typ types.Type) *types.TypeName {
	if pointer, ok := types.Unalias(typ).(*types.Pointer); ok {
		typ = pointer.Elem()
	}

	named, ok := types.Unalias(typ).(*types.Named)
	if !ok {
		return nil
	}

	return named.Obj()
}

func method(typ types.Type, name string) *types.Func {
	object, _, _ := types.LookupFieldOrMethod(typ, false, nil, name)
	fn, ok := object.(*types.Func)
	if !ok {
		return nil
	}

	return fn
}

func hasMethod(typ types.Type, name string) bool { return method(typ, name) != nil }

// hasShutdown reports whether typ has a Shutdown(context.Context) error.
func hasShutdown(typ types.Type) bool {
	fn := method(typ, "Shutdown")
	if fn == nil {
		return false
	}

	signature := fn.Signature()

	return signature.Params().Len() == 1 && signature.Results().Len() == 1 &&
		types.TypeString(signature.Params().At(0).Type(), nil) == "context.Context" &&
		types.TypeString(signature.Results().At(0).Type(), nil) == "error"
}
