// Package cookiescfg registers a cookies.Manager with a do injector.
//
// Unlike its sibling config subpackages it declares no Config and no Option of
// its own: there is one cookie manager rather than a provider to select, and
// cookies.Config lives beside it in the cookies package. What remains here is
// the wiring — resolving the pillars an injector may or may not hold — which is
// the only part a leaf package cannot do for itself.
//
// The key ring is the consumer's to register, as a cookies.Encryptor:
//
//	do.ProvideValue[cookies.Encryptor](i, ring)
package cookiescfg

import (
	"github.com/primandproper/primitives-go/v3/cookies"
	"github.com/primandproper/primitives-go/v3/observability"

	"github.com/samber/do/v2"
)

// RegisterCookieManager registers a cookies.Manager with the injector.
//
// Consumers must provide a *cookies.Config and a cookies.Encryptor, the key ring
// cookies are encrypted with:
//
//	do.ProvideValue[cookies.Encryptor](i, ring)
//
// An encryption.EncryptorDecryptor in the container is not used in its place, so
// a missing cookies.Encryptor is an error when the manager is invoked. A
// deployment that wants one ring for both registers the same one under both
// types, and then has to keep an old key for as long as anything else needs it,
// not only until the cookies under it have expired.
func RegisterCookieManager(i do.Injector) {
	do.Provide(i, func(i do.Injector) (cookies.Manager, error) {
		pillars, err := observability.InvokePillars(i)
		if err != nil {
			return nil, err
		}

		manager, err := cookies.NewManager(
			do.MustInvoke[*cookies.Config](i),
			do.MustInvoke[cookies.Encryptor](i),
			cookies.WithLogger(pillars.Logger),
			cookies.WithTracerProvider(pillars.TracerProvider),
		)
		if err != nil {
			return nil, err
		}

		return manager, nil
	})
}
