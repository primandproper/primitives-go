package cookiescfg

import (
	"crypto/sha256"
	"testing"
	"time"

	"github.com/primandproper/primitives-go/v3/config"
	"github.com/primandproper/primitives-go/v3/cookies"
	"github.com/primandproper/primitives-go/v3/cryptography/encryption"
	"github.com/primandproper/primitives-go/v3/cryptography/encryption/aes"
	perrors "github.com/primandproper/primitives-go/v3/errors"
	"github.com/primandproper/primitives-go/v3/observability/tracing"
	tracingnoop "github.com/primandproper/primitives-go/v3/observability/tracing/noop"

	"github.com/samber/do/v2"
	"github.com/shoenig/test"
	"github.com/shoenig/test/must"
)

// ringForTest builds a real key ring holding only id, whose material is derived
// from it, so rings with different IDs share no key.
func ringForTest(t *testing.T, id encryption.KeyID) *encryption.Keyring {
	t.Helper()

	material := sha256.Sum256([]byte(id))

	cipher, err := aes.NewCipher(material[:])
	must.NoError(t, err)

	ring, err := encryption.NewKeyring(id, []encryption.RingKey{{ID: id, Cipher: cipher}})
	must.NoError(t, err)

	return ring
}

func TestRegisterCookieManager(T *testing.T) {
	T.Parallel()

	T.Run("standard", func(t *testing.T) {
		t.Parallel()

		cfg := &cookies.Config{
			Lifetime: config.Duration(24 * time.Hour),
		}

		i := do.New()
		do.ProvideValue(i, cfg)
		do.ProvideValue[cookies.Encryptor](i, ringForTest(t, "cookies"))
		do.ProvideValue[tracing.Provider](i, tracingnoop.NewTracerProvider())

		RegisterCookieManager(i)

		manager, err := do.Invoke[cookies.Manager](i)
		must.NoError(t, err)

		encoded, err := manager.Encode(t.Context(), "session", "value")
		must.NoError(t, err)

		var decoded string
		must.NoError(t, manager.Decode(t.Context(), "session", encoded, &decoded))
		test.EqOp(t, "value", decoded)

		_, err = do.Invoke[encryption.EncryptorDecryptor](i)
		test.ErrorIs(t, err, do.ErrServiceNotFound)
	})

	T.Run("encrypts with the cookie ring and not the shared one", func(t *testing.T) {
		t.Parallel()

		cfg := &cookies.Config{Lifetime: config.Duration(24 * time.Hour)}
		cookieRing, sharedRing := ringForTest(t, "cookies"), ringForTest(t, "shared")

		i := do.New()
		do.ProvideValue(i, cfg)
		do.ProvideValue[cookies.Encryptor](i, cookieRing)
		do.ProvideValue[encryption.EncryptorDecryptor](i, sharedRing)

		RegisterCookieManager(i)

		manager, err := do.Invoke[cookies.Manager](i)
		must.NoError(t, err)

		encoded, err := manager.Encode(t.Context(), "session", "value")
		must.NoError(t, err)

		underCookieRing, err := cookies.NewManager(cfg, cookieRing)
		must.NoError(t, err)

		underSharedRing, err := cookies.NewManager(cfg, sharedRing)
		must.NoError(t, err)

		var decoded string
		must.NoError(t, underCookieRing.Decode(t.Context(), "session", encoded, &decoded))
		test.EqOp(t, "value", decoded)

		test.ErrorIs(t, underSharedRing.Decode(t.Context(), "session", encoded, &decoded), encryption.ErrAuthenticationFailed)
	})

	T.Run("does not fall back to the shared encryptor", func(t *testing.T) {
		t.Parallel()

		i := do.New()
		do.ProvideValue(i, &cookies.Config{Lifetime: config.Duration(24 * time.Hour)})
		do.ProvideValue[encryption.EncryptorDecryptor](i, ringForTest(t, "shared"))

		RegisterCookieManager(i)

		_, err := do.Invoke[cookies.Manager](i)
		must.ErrorIs(t, err, do.ErrServiceNotFound)
		test.ErrorContains(t, err, "cookies.Encryptor")
	})
}

func TestRegisterEncryptor(T *testing.T) {
	T.Parallel()

	T.Run("supplies RegisterCookieManager and nothing else", func(t *testing.T) {
		t.Parallel()

		i := do.New()
		do.ProvideValue(i, t.Context())
		do.ProvideValue(i, &cookies.Config{Lifetime: config.Duration(24 * time.Hour)})
		do.ProvideValue(i, encryptorConfig("k1"))

		RegisterEncryptor(i)
		RegisterCookieManager(i)

		manager, err := do.Invoke[cookies.Manager](i)
		must.NoError(t, err)

		encoded, err := manager.Encode(t.Context(), "session", "value")
		must.NoError(t, err)

		var decoded string
		must.NoError(t, manager.Decode(t.Context(), "session", encoded, &decoded))
		test.EqOp(t, "value", decoded)

		_, err = do.Invoke[encryption.EncryptorDecryptor](i)
		test.ErrorIs(t, err, do.ErrServiceNotFound)

		_, err = do.Invoke[encryption.Keyset](i)
		test.ErrorIs(t, err, do.ErrServiceNotFound)
	})

	T.Run("leaves the shared encryptor and keyset alone", func(t *testing.T) {
		t.Parallel()

		cfg := &cookies.Config{Lifetime: config.Duration(24 * time.Hour)}
		sharedRing := ringForTest(t, "shared")
		sharedKeys := encryption.Keyset{"shared": []byte("not a cookie key")}

		i := do.New()
		do.ProvideValue(i, t.Context())
		do.ProvideValue(i, cfg)
		do.ProvideValue(i, encryptorConfig("k1"))
		do.ProvideValue(i, sharedKeys)
		do.ProvideValue[encryption.EncryptorDecryptor](i, sharedRing)

		RegisterEncryptor(i)
		RegisterCookieManager(i)

		manager, err := do.Invoke[cookies.Manager](i)
		must.NoError(t, err)

		encoded, err := manager.Encode(t.Context(), "session", "value")
		must.NoError(t, err)

		underSharedRing, err := cookies.NewManager(cfg, sharedRing)
		must.NoError(t, err)

		var decoded string
		test.ErrorIs(t, underSharedRing.Decode(t.Context(), "session", encoded, &decoded), encryption.ErrAuthenticationFailed)

		shared, err := do.Invoke[encryption.EncryptorDecryptor](i)
		must.NoError(t, err)
		test.True(t, shared == encryption.EncryptorDecryptor(sharedRing))

		keys, err := do.Invoke[encryption.Keyset](i)
		must.NoError(t, err)
		test.Eq(t, sharedKeys, keys)
	})

	T.Run("surfaces a config with no keys", func(t *testing.T) {
		t.Parallel()

		cfg := encryptorConfig("k1")
		cfg.Keys = nil

		i := do.New()
		do.ProvideValue(i, t.Context())
		do.ProvideValue(i, cfg)

		RegisterEncryptor(i)

		_, err := do.Invoke[cookies.Encryptor](i)
		test.ErrorIs(t, err, perrors.ErrEmptyInputProvided)
	})
}
