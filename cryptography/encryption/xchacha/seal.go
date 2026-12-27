package xchacha

import (
	"context"
	"io"

	"github.com/primandproper/primitives-go/v3/observability"
	"github.com/primandproper/primitives-go/v3/observability/keys"
)

// Seal encrypts plaintext, authenticating associatedData alongside it.
//
// The output is nonce || ciphertext || tag, unencoded. A caller that needs text
// can encode it at the boundary that needs it.
func (e *Cipher) Seal(ctx context.Context, plaintext, associatedData []byte) ([]byte, error) {
	_, op := e.o11y.Begin(ctx, observability.WithValue(keys.LengthKey, len(plaintext)))
	defer op.End()

	nonce := make([]byte, e.aead.NonceSize())
	if _, err := io.ReadFull(e.random, nonce); err != nil {
		return nil, op.Error(err, "generating nonce")
	}

	return e.aead.Seal(nonce, nonce, plaintext, associatedData), nil
}
