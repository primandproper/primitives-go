package cookiescfg

import (
	"testing"
	"time"

	"github.com/primandproper/primitives-go/v3/config"
	"github.com/primandproper/primitives-go/v3/cookies"
	"github.com/primandproper/primitives-go/v3/cryptography/encryption"
	encryptionmock "github.com/primandproper/primitives-go/v3/cryptography/encryption/mock"
	"github.com/primandproper/primitives-go/v3/observability/tracing"
	tracingnoop "github.com/primandproper/primitives-go/v3/observability/tracing/noop"

	"github.com/samber/do/v2"
	"github.com/shoenig/test"
	"github.com/shoenig/test/must"
)

func TestRegisterCookieManager(T *testing.T) {
	T.Parallel()

	T.Run("standard", func(t *testing.T) {
		t.Parallel()

		cfg := &cookies.Config{
			Lifetime: config.Duration(24 * time.Hour),
		}

		i := do.New()
		do.ProvideValue(i, cfg)
		do.ProvideValue[encryption.EncryptorDecryptor](i, &encryptionmock.EncryptorDecryptorMock{})
		do.ProvideValue[tracing.Provider](i, tracingnoop.NewTracerProvider())

		RegisterCookieManager(i)

		manager, err := do.Invoke[cookies.Manager](i)
		must.NoError(t, err)
		test.NotNil(t, manager)
	})

	T.Run("without an encryptor", func(t *testing.T) {
		t.Parallel()

		i := do.New()
		do.ProvideValue(i, &cookies.Config{Lifetime: config.Duration(24 * time.Hour)})

		RegisterCookieManager(i)

		_, err := do.Invoke[cookies.Manager](i)
		test.Error(t, err)
	})
}
