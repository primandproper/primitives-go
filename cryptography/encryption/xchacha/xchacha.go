package xchacha

import (
	"crypto/cipher"
	"crypto/rand"
	"io"

	"github.com/primandproper/primitives-go/v3/cryptography/encryption"
	"github.com/primandproper/primitives-go/v3/errors"
	"github.com/primandproper/primitives-go/v3/observability"

	"golang.org/x/crypto/chacha20poly1305"
)

const name = "xchacha_cipher"

// KeyLength is the key size this package accepts, in bytes. It is the only size
// XChaCha20-Poly1305 has.
const KeyLength = 32

// Cipher is the XChaCha20-Poly1305 encryption.Cipher implementation. It is
// exported, and returned by NewCipher, so a caller who has chosen
// XChaCha20-Poly1305 can depend on that choice rather than on the interface
// every cipher shares.
type Cipher struct {
	o11y observability.Observer
	aead cipher.AEAD
	// random is the nonce source, always crypto/rand.Reader outside this
	// package's own tests. It is a field rather than a direct call so the
	// exhausted-entropy path, and a published test vector's fixed nonce, can be
	// exercised without swapping a global that every other parallel test in the
	// process would see.
	random io.Reader
}

var _ encryption.Cipher = (*Cipher)(nil)

// NewCipher builds an XChaCha20-Poly1305 Cipher over key.
func NewCipher(key []byte, opts ...Option) (*Cipher, error) {
	if len(key) != KeyLength {
		return nil, errors.Wrapf(encryption.ErrIncorrectKeyLength, "xchacha cipher: want %d bytes, got %d", KeyLength, len(key))
	}

	o := newOptions(opts)

	// Not reachable with a key already length-checked, which is the only thing
	// NewX rejects. Forwarded rather than ignored in case that ever changes.
	aead, err := chacha20poly1305.NewX(key)
	if err != nil {
		return nil, errors.Wrap(err, "xchacha cipher: creating aead")
	}

	return &Cipher{
		o11y:   observability.NewObserver(name, o.logger, o.tracerProvider),
		aead:   aead,
		random: rand.Reader,
	}, nil
}
