package cookiescfg

import (
	"context"

	"github.com/primandproper/primitives-go/v3/cookies"
	"github.com/primandproper/primitives-go/v3/observability"

	"github.com/samber/do/v2"
)

// RegisterEncryptor registers the cookies.Encryptor built from the container's
// *EncryptorConfig, which is what RegisterCookieManager resolves.
//
// It neither registers nor reads an encryption.Keyset or an
// encryption.EncryptorDecryptor: those belong to whatever else the container
// encrypts.
func RegisterEncryptor(i do.Injector) {
	do.Provide(i, func(i do.Injector) (cookies.Encryptor, error) {
		pillars, err := observability.InvokePillars(i)
		if err != nil {
			return nil, err
		}

		return NewEncryptor(
			do.MustInvoke[context.Context](i),
			do.MustInvoke[*EncryptorConfig](i),
			WithPillars(pillars),
		)
	})
}

// RegisterCookieManager registers a cookies.Manager with the injector.
//
// Consumers must provide a *cookies.Config and a cookies.Encryptor, the key ring
// cookies are encrypted with. RegisterEncryptor supplies the ring from
// configuration, and an application that builds its own registers that instead:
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
