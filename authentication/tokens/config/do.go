package tokenscfg

import (
	"context"
	"crypto/ed25519"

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

// RegisterTokenVerifier registers a tokens.Verifier with the injector, for a
// service that checks tokens and does not mint them.
//
// Consumers must provide a *VerifierConfig and a
// map[tokens.KeyID]ed25519.PublicKey into the container. As with
// RegisterTokenIssuer, every key that outstanding tokens may name belongs in it.
func RegisterTokenVerifier(i do.Injector) {
	do.Provide(i, func(i do.Injector) (tokens.Verifier, error) {
		pillars, err := observability.InvokePillars(i)
		if err != nil {
			return nil, err
		}

		return NewTokenVerifier(
			do.MustInvoke[context.Context](i),
			do.MustInvoke[*VerifierConfig](i),
			do.MustInvoke[map[tokens.KeyID]ed25519.PublicKey](i),
			WithPillars(pillars),
		)
	})
}
