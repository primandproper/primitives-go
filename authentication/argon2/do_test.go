package argon2_test

import (
	"testing"

	"github.com/primandproper/primitives-go/v3/authentication"
	"github.com/primandproper/primitives-go/v3/authentication/argon2"

	"github.com/samber/do/v2"
	"github.com/shoenig/test"
	"github.com/shoenig/test/must"
)

func TestRegisterAuthenticator(T *testing.T) {
	T.Parallel()

	T.Run("standard", func(t *testing.T) {
		t.Parallel()

		i := do.New()
		do.ProvideValue(i, &argon2.Config{})

		argon2.RegisterAuthenticator(i)

		authenticator, err := do.Invoke[authentication.Authenticator](i)
		must.NoError(t, err)
		must.NotNil(t, authenticator)

		_, ok := authenticator.(authentication.Rehasher)
		test.True(t, ok)
	})

	T.Run("a config below the floor is an error and a nil interface", func(t *testing.T) {
		t.Parallel()

		i := do.New()
		do.ProvideValue(i, &argon2.Config{MemoryKiB: 1})

		argon2.RegisterAuthenticator(i)

		authenticator, err := do.Invoke[authentication.Authenticator](i)
		must.Error(t, err)
		test.True(t, authenticator == nil)
	})

	T.Run("without a config", func(t *testing.T) {
		t.Parallel()

		i := do.New()

		argon2.RegisterAuthenticator(i)

		_, err := do.Invoke[authentication.Authenticator](i)
		test.Error(t, err)
	})
}
