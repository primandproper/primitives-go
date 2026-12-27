package argon2

import (
	"github.com/primandproper/primitives-go/v3/authentication"
	"github.com/primandproper/primitives-go/v3/observability"

	"github.com/samber/do/v2"
)

// RegisterAuthenticator registers an authentication.Authenticator with the
// injector, built from the injector's *Config. The registered value is an
// *Authenticator, so it also satisfies authentication.Rehasher.
func RegisterAuthenticator(i do.Injector) {
	do.Provide(i, func(i do.Injector) (authentication.Authenticator, error) {
		pillars, err := observability.InvokePillars(i)
		if err != nil {
			return nil, err
		}

		authenticator, err := NewAuthenticator(
			do.MustInvoke[*Config](i),
			WithLogger(pillars.Logger),
			WithTracerProvider(pillars.TracerProvider),
		)
		if err != nil {
			return nil, err
		}

		return authenticator, nil
	})
}
