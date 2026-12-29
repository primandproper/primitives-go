package cookies

import (
	"context"
	"crypto/sha256"
	"encoding/base64"
	"encoding/binary"
	"net/http"
	"strings"
	"testing"
	"time"

	clockmock "github.com/primandproper/primitives-go/v3/clock/mock"
	"github.com/primandproper/primitives-go/v3/config"
	"github.com/primandproper/primitives-go/v3/cryptography/encryption"
	"github.com/primandproper/primitives-go/v3/cryptography/encryption/aes"
	encryptionmock "github.com/primandproper/primitives-go/v3/cryptography/encryption/mock"
	platformerrors "github.com/primandproper/primitives-go/v3/errors"
	"github.com/primandproper/primitives-go/v3/observability"
	"github.com/primandproper/primitives-go/v3/observability/keys"

	"github.com/shoenig/test"
	"github.com/shoenig/test/must"
)

func buildConfigForTest() *Config {
	return &Config{Lifetime: config.Duration(time.Hour)}
}

// ringForTest builds a real key ring holding ids and encrypting under current.
// Each key's material is derived from its ID, so two rings agree about a key
// they share.
func ringForTest(tb testing.TB, current encryption.KeyID, ids ...encryption.KeyID) *encryption.Keyring {
	tb.Helper()

	ringKeys := make([]encryption.RingKey, 0, len(ids))

	for _, id := range ids {
		material := sha256.Sum256([]byte(id))

		cipher, err := aes.NewCipher(material[:])
		must.NoError(tb, err)

		ringKeys = append(ringKeys, encryption.RingKey{ID: id, Cipher: cipher})
	}

	ring, err := encryption.NewKeyring(current, ringKeys)
	must.NoError(tb, err)

	return ring
}

// clockAt is a Clock that reads *now, so a test moves time by assigning to it.
func clockAt(now *time.Time) *clockmock.ClockMock {
	return &clockmock.ClockMock{NowFunc: func() time.Time { return *now }}
}

func newManagerForTest(t *testing.T, opts ...Option) *CookieManager {
	t.Helper()

	m, err := NewManager(buildConfigForTest(), ringForTest(t, "k1", "k1"), opts...)
	must.NoError(t, err)

	return m
}

// newRecordingManager builds a manager with a RecordingObserver swapped in, so a
// test can both drive a method and assert the operation it observed.
func newRecordingManager(t *testing.T) (*CookieManager, *observability.RecordingObserver) {
	t.Helper()

	m := newManagerForTest(t)

	obs := observability.NewRecordingObserver()
	m.o11y = obs

	return m, obs
}

func TestNewManager(T *testing.T) {
	T.Parallel()

	T.Run("standard", func(t *testing.T) {
		t.Parallel()

		m, err := NewManager(buildConfigForTest(), ringForTest(t, "k1", "k1"))
		test.NoError(t, err)
		test.NotNil(t, m)
	})

	T.Run("with nil config", func(t *testing.T) {
		t.Parallel()

		m, err := NewManager(nil, ringForTest(t, "k1", "k1"))
		test.ErrorIs(t, err, platformerrors.ErrNilInputParameter)
		test.Nil(t, m)
	})

	T.Run("with nil encryptor", func(t *testing.T) {
		t.Parallel()

		m, err := NewManager(buildConfigForTest(), nil)
		test.ErrorIs(t, err, platformerrors.ErrNilInputParameter)
		test.Nil(t, m)
	})

	T.Run("rejects an invalid config", func(t *testing.T) {
		t.Parallel()

		cfg := buildConfigForTest()
		cfg.SameSite = SameSiteNone
		cfg.SecureOnly = false

		m, err := NewManager(cfg, ringForTest(t, "k1", "k1"))
		test.Error(t, err)
		test.Nil(t, m)
	})

	T.Run("rejects a config with no lifetime", func(t *testing.T) {
		t.Parallel()

		m, err := NewManager(&Config{}, ringForTest(t, "k1", "k1"))
		test.Error(t, err)
		test.Nil(t, m)
	})
}

type example struct {
	Name string
}

func Test_manager_Encode(T *testing.T) {
	T.Parallel()

	T.Run("standard", func(t *testing.T) {
		t.Parallel()

		ctx := t.Context()

		m, obs := newRecordingManager(t)

		actual, err := m.Encode(ctx, "test", &example{Name: t.Name()})
		must.NoError(t, err)
		test.NotEq(t, "", actual)

		// Encode opens (and ends) exactly one observed operation.
		must.SliceLen(t, 1, obs.Operations)
		test.True(t, obs.Operations[0].Ended)

		obs.ObservedOperationWithData(t, map[string]any{
			keys.NameKey: "test",
		})
	})

	T.Run("with unencodable value", func(t *testing.T) {
		t.Parallel()

		ctx := t.Context()

		m := newManagerForTest(t)

		// Functions have no JSON representation.
		actual, err := m.Encode(ctx, "test", func() {})
		test.Error(t, err)
		test.EqOp(t, "", actual)
	})

	T.Run("with a failing encryptor", func(t *testing.T) {
		t.Parallel()

		errEncrypt := platformerrors.New("encrypting")
		m, err := NewManager(buildConfigForTest(), &encryptionmock.EncryptorDecryptorMock{
			EncryptFunc: func(context.Context, []byte, []byte) ([]byte, error) { return nil, errEncrypt },
		})
		must.NoError(t, err)

		actual, err := m.Encode(t.Context(), "test", "value")
		test.ErrorIs(t, err, errEncrypt)
		test.EqOp(t, "", actual)
	})

	T.Run("writes the documented format", func(t *testing.T) {
		t.Parallel()

		now := time.Unix(1_800_000_000, 0)
		ring := ringForTest(t, "k1", "k1")

		m, err := NewManager(buildConfigForTest(), ring, WithClock(clockAt(&now)))
		must.NoError(t, err)

		encoded, err := m.Encode(t.Context(), "test", &example{Name: "someone"})
		must.NoError(t, err)

		ciphertext, err := base64.RawURLEncoding.DecodeString(encoded)
		must.NoError(t, err)

		plaintext, err := ring.Decrypt(t.Context(), ciphertext, []byte("cookie:test"))
		must.NoError(t, err)

		test.EqOp(t, uint64(1_800_000_000), binary.BigEndian.Uint64(plaintext[:8]))
		test.EqOp(t, `{"Name":"someone"}`, string(plaintext[8:]))
	})

	T.Run("bounds the encoded length at 4096 bytes", func(t *testing.T) {
		t.Parallel()

		// An encryptor that changes nothing makes the length exact: 3072 bytes
		// of plaintext is 4096 of base64. Eight are the issue time and two are
		// the JSON string's quotes.
		m, err := NewManager(buildConfigForTest(), &encryptionmock.EncryptorDecryptorMock{
			EncryptFunc: func(_ context.Context, plaintext, _ []byte) ([]byte, error) { return plaintext, nil },
		})
		must.NoError(t, err)

		longest := strings.Repeat("a", 3072-8-2)

		encoded, err := m.Encode(t.Context(), "test", longest)
		must.NoError(t, err)
		test.EqOp(t, 4096, len(encoded))

		encoded, err = m.Encode(t.Context(), "test", longest+"a")
		test.ErrorIs(t, err, ErrValueTooLong)
		test.EqOp(t, "", encoded)
	})
}

func Test_manager_Decode(T *testing.T) {
	T.Parallel()

	T.Run("standard", func(t *testing.T) {
		t.Parallel()

		ctx := t.Context()

		m, obs := newRecordingManager(t)

		encoded, err := m.Encode(ctx, "test", &example{Name: t.Name()})
		must.NoError(t, err)
		test.NotEq(t, "", encoded)

		var actual example
		must.NoError(t, m.Decode(ctx, "test", encoded, &actual))
		test.EqOp(t, actual.Name, t.Name())

		// Both Encode and Decode opened (and ended) an observed operation, each
		// attaching the cookie name.
		must.SliceLen(t, 2, obs.Operations)
		test.True(t, obs.Operations[0].Ended)
		test.True(t, obs.Operations[1].Ended)
		obs.Operations[0].Observed(t, observability.ObservedKeyValue(keys.NameKey, "test"))
		obs.Operations[1].Observed(t, observability.ObservedKeyValue(keys.NameKey, "test"))
	})

	T.Run("with invalid encoded value", func(t *testing.T) {
		t.Parallel()

		ctx := t.Context()

		m := newManagerForTest(t)

		var actual example
		test.Error(t, m.Decode(ctx, "test", "this-is-not-a-valid-cookie", &actual))
	})

	T.Run("under another name", func(t *testing.T) {
		t.Parallel()

		m := newManagerForTest(t)

		encoded, err := m.Encode(t.Context(), "a", &example{Name: t.Name()})
		must.NoError(t, err)

		var actual example
		test.ErrorIs(t, m.Decode(t.Context(), "b", encoded, &actual), encryption.ErrAuthenticationFailed)
		test.EqOp(t, example{}, actual)
	})

	T.Run("across a key rotation", func(t *testing.T) {
		t.Parallel()

		ctx := t.Context()

		managerWith := func(current encryption.KeyID, ids ...encryption.KeyID) *CookieManager {
			m, err := NewManager(buildConfigForTest(), ringForTest(t, current, ids...))
			must.NoError(t, err)

			return m
		}

		encoded, err := managerWith("k1", "k1", "k2").Encode(ctx, "test", &example{Name: t.Name()})
		must.NoError(t, err)

		var actual example
		must.NoError(t, managerWith("k2", "k1", "k2").Decode(ctx, "test", encoded, &actual))
		test.EqOp(t, t.Name(), actual.Name)

		err = managerWith("k2", "k2").Decode(ctx, "test", encoded, &actual)
		test.ErrorIs(t, err, encryption.ErrAuthenticationFailed)
		// Which keys the ring holds is not the caller's business.
		test.False(t, platformerrors.Is(err, encryption.ErrUnknownKeyID))
		test.StrNotContains(t, err.Error(), "k1")
	})

	T.Run("enforces the lifetime", func(t *testing.T) {
		t.Parallel()

		ctx := t.Context()
		issuedAt := time.Date(2026, time.August, 3, 12, 0, 0, 0, time.UTC)
		now := issuedAt
		m := newManagerForTest(t, WithClock(clockAt(&now)))

		encoded, err := m.Encode(ctx, "test", &example{Name: t.Name()})
		must.NoError(t, err)

		var actual example

		now = issuedAt.Add(time.Hour - time.Second)
		must.NoError(t, m.Decode(ctx, "test", encoded, &actual))
		test.EqOp(t, t.Name(), actual.Name)

		actual = example{}
		now = issuedAt.Add(time.Hour + time.Second)
		test.ErrorIs(t, m.Decode(ctx, "test", encoded, &actual), ErrExpired)
		test.EqOp(t, example{}, actual)
	})

	T.Run("rejects every changed byte", func(t *testing.T) {
		t.Parallel()

		ctx := t.Context()
		m := newManagerForTest(t)

		// Three lengths in a row cover all three ways base64 can end, two of
		// which leave unused bits in the final character.
		for _, name := range []string{"a", "ab", "abc"} {
			encoded, err := m.Encode(ctx, "test", &example{Name: name})
			must.NoError(t, err)

			for i := range len(encoded) {
				for bit := range 8 {
					tampered := []byte(encoded)
					tampered[i] ^= 1 << bit

					var actual example
					err = m.Decode(ctx, "test", string(tampered), &actual)
					must.Error(t, err, must.Sprintf("byte %d, bit %d", i, bit))
					must.True(t,
						platformerrors.Is(err, encryption.ErrAuthenticationFailed) || platformerrors.Is(err, ErrMalformed),
						must.Sprintf("byte %d, bit %d: %v", i, bit, err))
				}
			}
		}
	})

	T.Run("reports every rejected frame alike", func(t *testing.T) {
		t.Parallel()

		ctx := t.Context()
		m := newManagerForTest(t)

		encoded, err := m.Encode(ctx, "test", &example{Name: t.Name()})
		must.NoError(t, err)

		var messages []string

		// The version, the key ID length (longer than the frame, and zero), the
		// key ID, and the tag.
		for _, change := range []struct {
			index int
			value byte
		}{{0, 9}, {1, 255}, {1, 0}, {2, 'x'}, {-1, 0}} {
			ciphertext, decodeErr := base64.RawURLEncoding.DecodeString(encoded)
			must.NoError(t, decodeErr)

			if change.index < 0 {
				ciphertext[len(ciphertext)-1] ^= 1
			} else {
				ciphertext[change.index] = change.value
			}

			err = m.Decode(ctx, "test", base64.RawURLEncoding.EncodeToString(ciphertext), &example{})
			must.ErrorIs(t, err, encryption.ErrAuthenticationFailed)
			messages = append(messages, err.Error())
		}

		for _, message := range messages {
			test.EqOp(t, messages[0], message)
		}
	})

	T.Run("with a malformed value", func(t *testing.T) {
		t.Parallel()

		m := newManagerForTest(t)

		for _, value := range []string{"", "not base64!", "AAAA"} {
			err := m.Decode(t.Context(), "test", value, &example{})
			test.ErrorIs(t, err, ErrMalformed, test.Sprintf("value %q", value))
		}
	})

	T.Run("with an authentic value too short for an issue time", func(t *testing.T) {
		t.Parallel()

		ring := ringForTest(t, "k1", "k1")
		m, err := NewManager(buildConfigForTest(), ring)
		must.NoError(t, err)

		ciphertext, err := ring.Encrypt(t.Context(), []byte("short"), []byte("cookie:test"))
		must.NoError(t, err)

		err = m.Decode(t.Context(), "test", base64.RawURLEncoding.EncodeToString(ciphertext), &example{})
		test.ErrorIs(t, err, ErrMalformed)
	})

	T.Run("does not call a failure to decrypt a forgery", func(t *testing.T) {
		t.Parallel()

		m, err := NewManager(buildConfigForTest(), &encryptionmock.EncryptorDecryptorMock{
			DecryptFunc: func(context.Context, []byte, []byte) ([]byte, error) { return nil, context.Canceled },
		})
		must.NoError(t, err)

		err = m.Decode(t.Context(), "test", strings.Repeat("A", 64), &example{})
		test.ErrorIs(t, err, context.Canceled)
		test.False(t, platformerrors.Is(err, encryption.ErrAuthenticationFailed))
	})

	T.Run("into the wrong type", func(t *testing.T) {
		t.Parallel()

		m := newManagerForTest(t)

		encoded, err := m.Encode(t.Context(), "test", "a string")
		must.NoError(t, err)

		var actual int
		test.Error(t, m.Decode(t.Context(), "test", encoded, &actual))
	})
}

func Test_manager_BuildCookie(T *testing.T) {
	T.Parallel()

	T.Run("applies configured security attributes", func(t *testing.T) {
		t.Parallel()

		ctx := t.Context()

		cfg := buildConfigForTest()
		cfg.Domain = "example.com"
		cfg.Lifetime = config.Duration(time.Hour)
		cfg.SecureOnly = true

		m, err := NewManager(cfg, ringForTest(t, "k1", "k1"))
		must.NoError(t, err)

		cookie, err := m.BuildCookie(ctx, "session", &example{Name: t.Name()})
		must.NoError(t, err)
		must.NotNil(t, cookie)

		test.EqOp(t, "session", cookie.Name)
		test.NotEq(t, "", cookie.Value)
		test.EqOp(t, "/", cookie.Path)
		test.EqOp(t, "example.com", cookie.Domain)
		test.True(t, cookie.HttpOnly)
		test.True(t, cookie.Secure)
		test.EqOp(t, http.SameSiteLaxMode, cookie.SameSite)
		test.EqOp(t, int(time.Hour.Seconds()), cookie.MaxAge)

		// The embedded value must still round-trip back through Decode.
		var got example
		must.NoError(t, m.Decode(ctx, "session", cookie.Value, &got))
		test.EqOp(t, t.Name(), got.Name)
	})

	T.Run("honors a configured SameSite policy", func(t *testing.T) {
		t.Parallel()

		ctx := t.Context()

		cfg := buildConfigForTest()
		cfg.SameSite = SameSiteStrict

		m, err := NewManager(cfg, ringForTest(t, "k1", "k1"))
		must.NoError(t, err)

		cookie, err := m.BuildCookie(ctx, "session", &example{Name: t.Name()})
		must.NoError(t, err)
		must.NotNil(t, cookie)

		test.EqOp(t, http.SameSiteStrictMode, cookie.SameSite)
	})

	T.Run("expires with the lifetime and stays non-secure by default", func(t *testing.T) {
		t.Parallel()

		ctx := t.Context()

		now := time.Date(2026, time.August, 3, 12, 0, 0, 0, time.UTC)
		m := newManagerForTest(t, WithClock(clockAt(&now)))

		cookie, err := m.BuildCookie(ctx, "session", &example{Name: t.Name()})
		must.NoError(t, err)
		must.NotNil(t, cookie)

		test.EqOp(t, int(time.Hour.Seconds()), cookie.MaxAge)
		test.EqOp(t, now.Add(time.Hour), cookie.Expires)
		test.False(t, cookie.Secure)
		// HttpOnly and SameSite are non-negotiable defaults regardless of config.
		test.True(t, cookie.HttpOnly)
		test.EqOp(t, http.SameSiteLaxMode, cookie.SameSite)
	})

	T.Run("with unencodable value", func(t *testing.T) {
		t.Parallel()

		ctx := t.Context()

		m := newManagerForTest(t)

		cookie, err := m.BuildCookie(ctx, "session", func() {})
		test.Error(t, err)
		test.Nil(t, cookie)
	})

	T.Run("with a value too long for a browser", func(t *testing.T) {
		t.Parallel()

		cookie, err := newManagerForTest(t).BuildCookie(t.Context(), "session", strings.Repeat("a", 4096))
		test.ErrorIs(t, err, ErrValueTooLong)
		test.Nil(t, cookie)
	})
}
