package tokenscfg

import (
	"context"

	"github.com/primandproper/primitives-go/v3/authentication/tokens"
	"github.com/primandproper/primitives-go/v3/observability"

	"github.com/samber/do/v2"
)

// RegisterTokenIssuer registers a tokens.IssuerVerifier with the injector.
//
// Consumers must provide a tokens.Keyset into the container (e.g. via
// do.ProvideValue(i, tokens.Keyset{"k1": material})). Every key that outstanding
// tokens may name belongs in it, not just the current one: a token naming a key
// that is missing is rejected.
func RegisterTokenIssuer(i do.Injector) {
	do.Provide(i, func(i do.Injector) (tokens.IssuerVerifier, error) {
		pillars, err := observability.InvokePillars(i)
		if err != nil {
			return nil, err
		}

		return NewTokenIssuer(
			do.MustInvoke[context.Context](i),
			do.MustInvoke[*Config](i),
			do.MustInvoke[tokens.Keyset](i),
			WithPillars(pillars),
		)
	})
}
