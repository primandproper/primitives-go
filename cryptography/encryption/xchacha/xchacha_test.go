package xchacha

import (
	"bytes"
	"encoding/hex"
	"slices"
	"testing"

	"github.com/primandproper/primitives-go/v3/cryptography/encryption"
	"github.com/primandproper/primitives-go/v3/errors"

	"github.com/shoenig/test"
	"github.com/shoenig/test/must"
)

// key is 32 bytes, the only size XChaCha20-Poly1305 has.
var key = []byte("0123456789abcdef0123456789abcdef")

func newCipher(t *testing.T) encryption.Cipher {
	t.Helper()

	c, err := NewCipher(key)
	must.NoError(t, err)

	return c
}

func TestNewCipher(T *testing.T) {
	T.Parallel()

	T.Run("builds from a 32 byte key", func(t *testing.T) {
		t.Parallel()

		c, err := NewCipher(key)
		must.NoError(t, err)
		test.NotNil(t, c)
	})

	T.Run("rejects a short key", func(t *testing.T) {
		t.Parallel()

		_, err := NewCipher([]byte("too short"))
		test.ErrorIs(t, err, encryption.ErrIncorrectKeyLength)
	})

	T.Run("rejects a 16 byte key", func(t *testing.T) {
		t.Parallel()

		_, err := NewCipher(make([]byte, 16))
		test.ErrorIs(t, err, encryption.ErrIncorrectKeyLength)
	})

	T.Run("rejects an empty key", func(t *testing.T) {
		t.Parallel()

		_, err := NewCipher(nil)
		test.ErrorIs(t, err, encryption.ErrIncorrectKeyLength)
	})
}

func TestCipher_RoundTrip(T *testing.T) {
	T.Parallel()

	T.Run("seals and opens", func(t *testing.T) {
		t.Parallel()

		c := newCipher(t)

		sealed, err := c.Seal(t.Context(), []byte("secret"), nil)
		must.NoError(t, err)

		opened, err := c.Open(t.Context(), sealed, nil)
		must.NoError(t, err)

		test.Eq(t, []byte("secret"), opened)
	})

	T.Run("binds associated data", func(t *testing.T) {
		t.Parallel()

		c := newCipher(t)

		sealed, err := c.Seal(t.Context(), []byte("secret"), []byte("row-7"))
		must.NoError(t, err)

		opened, err := c.Open(t.Context(), sealed, []byte("row-7"))
		must.NoError(t, err)

		test.Eq(t, []byte("secret"), opened)
	})

	T.Run("round trips binary plaintext", func(t *testing.T) {
		t.Parallel()

		// The byte surface exists so that compressed or otherwise non-UTF-8
		// payloads survive without an encoding step.
		c := newCipher(t)

		plaintext := []byte{0x00, 0xff, 0xfe, 0x80, 0x01}

		sealed, err := c.Seal(t.Context(), plaintext, nil)
		must.NoError(t, err)

		opened, err := c.Open(t.Context(), sealed, nil)
		must.NoError(t, err)

		test.Eq(t, plaintext, opened)
	})

	T.Run("round trips an empty plaintext", func(t *testing.T) {
		t.Parallel()

		c := newCipher(t)

		sealed, err := c.Seal(t.Context(), nil, nil)
		must.NoError(t, err)

		opened, err := c.Open(t.Context(), sealed, nil)
		must.NoError(t, err)

		test.SliceEmpty(t, opened)
	})

	T.Run("a fresh nonce makes each sealing distinct", func(t *testing.T) {
		t.Parallel()

		c := newCipher(t)

		first, err := c.Seal(t.Context(), []byte("secret"), nil)
		must.NoError(t, err)

		second, err := c.Seal(t.Context(), []byte("secret"), nil)
		must.NoError(t, err)

		// Identical plaintext under identical key must not produce identical
		// bytes, or equal values become visibly equal at rest.
		test.NotEq(t, first, second)
	})
}

func TestCipher_Authentication(T *testing.T) {
	T.Parallel()

	T.Run("mismatched associated data fails", func(t *testing.T) {
		t.Parallel()

		c := newCipher(t)

		sealed, err := c.Seal(t.Context(), []byte("secret"), []byte("row-7"))
		must.NoError(t, err)

		_, err = c.Open(t.Context(), sealed, []byte("row-8"))
		test.ErrorIs(t, err, encryption.ErrAuthenticationFailed)
	})

	T.Run("omitted associated data fails", func(t *testing.T) {
		t.Parallel()

		c := newCipher(t)

		sealed, err := c.Seal(t.Context(), []byte("secret"), []byte("row-7"))
		must.NoError(t, err)

		_, err = c.Open(t.Context(), sealed, nil)
		test.ErrorIs(t, err, encryption.ErrAuthenticationFailed)
	})

	T.Run("a tampered ciphertext fails", func(t *testing.T) {
		t.Parallel()

		c := newCipher(t)

		sealed, err := c.Seal(t.Context(), []byte("secret"), nil)
		must.NoError(t, err)

		// Every position, so the nonce, the body and the tag are each covered.
		for i := range sealed {
			tampered := bytes.Clone(sealed)
			tampered[i] ^= 0xff

			_, err = c.Open(t.Context(), tampered, nil)
			test.ErrorIs(t, err, encryption.ErrAuthenticationFailed, test.Sprintf("byte %d", i))
		}
	})

	T.Run("the wrong key fails", func(t *testing.T) {
		t.Parallel()

		c := newCipher(t)

		sealed, err := c.Seal(t.Context(), []byte("secret"), nil)
		must.NoError(t, err)

		other, err := NewCipher([]byte("fedcba9876543210fedcba9876543210"))
		must.NoError(t, err)

		// Indistinguishable from tampering on purpose: telling the caller
		// which one it was tells an attacker the same thing.
		_, err = other.Open(t.Context(), sealed, nil)
		test.ErrorIs(t, err, encryption.ErrAuthenticationFailed)
	})

	T.Run("a ciphertext too short for a nonce and tag is malformed", func(t *testing.T) {
		t.Parallel()

		c := newCipher(t)

		// An empty plaintext seals to exactly a nonce and a tag, so every
		// proper prefix of it is too short.
		sealed, err := c.Seal(t.Context(), nil, nil)
		must.NoError(t, err)

		for i := range sealed {
			_, err = c.Open(t.Context(), sealed[:i], nil)
			test.ErrorIs(t, err, encryption.ErrMalformedCiphertext, test.Sprintf("%d bytes", i))
		}
	})
}

func TestCipher_KnownAnswer(T *testing.T) {
	T.Parallel()

	// draft-irtf-cfrg-xchacha, appendix A.3.1.
	decode := func(t *testing.T, s string) []byte {
		t.Helper()

		b, err := hex.DecodeString(s)
		must.NoError(t, err)

		return b
	}

	setup := func(t *testing.T) (c *Cipher, plaintext, associatedData, sealed []byte) {
		t.Helper()

		c, err := NewCipher(decode(t, "808182838485868788898a8b8c8d8e8f909192939495969798999a9b9c9d9e9f"))
		must.NoError(t, err)

		nonce := decode(t, "404142434445464748494a4b4c4d4e4f5051525354555657")
		c.random = bytes.NewReader(nonce)

		plaintext = []byte("Ladies and Gentlemen of the class of '99: If I could offer you only one tip for the future, sunscreen would be it.")
		associatedData = decode(t, "50515253c0c1c2c3c4c5c6c7")
		sealed = slices.Concat(nonce, decode(t, "bd6d179d3e83d43b9576579493c0e939572a1700252bfaccbed2902c21396cbb"+
			"731c7f1b0b4aa6440bf3a82f4eda7e39ae64c6708c54c216cb96b72e1213b452"+
			"2f8c9ba40db5d945b11b69b982c1bb9e3f3fac2bc369488f76b2383565d3fff9"+
			"21f9664c97637da9768812f615c68b13b52e"+
			"c0875924c1c7987947deafd8780acf49"))

		return c, plaintext, associatedData, sealed
	}

	T.Run("seals to the published ciphertext", func(t *testing.T) {
		t.Parallel()

		c, plaintext, associatedData, want := setup(t)

		sealed, err := c.Seal(t.Context(), plaintext, associatedData)
		must.NoError(t, err)

		test.Eq(t, want, sealed)
	})

	T.Run("opens the published ciphertext", func(t *testing.T) {
		t.Parallel()

		c, want, associatedData, sealed := setup(t)

		opened, err := c.Open(t.Context(), sealed, associatedData)
		must.NoError(t, err)

		test.Eq(t, want, opened)
	})
}

// exhaustedReader stands in for an entropy source that has stopped answering.
type exhaustedReader struct{}

func (exhaustedReader) Read([]byte) (int, error) { return 0, errNoEntropy }

var errNoEntropy = errors.New("entropy source is exhausted")

func TestCipher_NonceFailure(T *testing.T) {
	T.Parallel()

	T.Run("a nonce that cannot be generated fails the seal", func(t *testing.T) {
		t.Parallel()

		// Sealing without a fresh nonce would reuse one, and nonce reuse is
		// not a degraded mode: it exposes the XOR of two plaintexts and allows
		// forgery. There is no sensible fallback, so this has to be a hard
		// failure.
		c, err := NewCipher(key)
		must.NoError(t, err)

		c.random = exhaustedReader{}

		_, err = c.Seal(t.Context(), []byte("secret"), nil)
		test.ErrorIs(t, err, errNoEntropy)
	})
}
