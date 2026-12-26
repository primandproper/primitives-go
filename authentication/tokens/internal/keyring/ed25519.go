package keyring

import (
	"bytes"
	"crypto/ed25519"

	"github.com/primandproper/primitives-go/v3/errors"
)

// ClonePrivateKey checks an Ed25519 private key and copies it, so that a caller
// who clears or reuses the slice afterwards does not change what tokens are
// signed with.
//
// The public half stored in the key has to be the one its seed derives. A key
// whose halves disagree signs without complaint, and nothing it signs verifies.
func ClonePrivateKey(key ed25519.PrivateKey) (ed25519.PrivateKey, error) {
	if len(key) == 0 {
		return nil, errors.Wrap(errors.ErrEmptyInputParameter, "Ed25519 private key")
	}

	if len(key) != ed25519.PrivateKeySize {
		return nil, errors.Wrapf(errors.ErrUnrecognizedInputValue,
			"Ed25519 private key is %d bytes, must be %d", len(key), ed25519.PrivateKeySize)
	}

	if !ed25519.NewKeyFromSeed(key.Seed()).Equal(key) {
		return nil, errors.Wrap(errors.ErrUnrecognizedInputValue, "Ed25519 private key does not match the public key stored with it")
	}

	return bytes.Clone(key), nil
}

// ClonePublicKey checks an Ed25519 public key's length and copies it.
func ClonePublicKey(key ed25519.PublicKey) (ed25519.PublicKey, error) {
	if len(key) == 0 {
		return nil, errors.Wrap(errors.ErrEmptyInputParameter, "Ed25519 public key")
	}

	if len(key) != ed25519.PublicKeySize {
		return nil, errors.Wrapf(errors.ErrUnrecognizedInputValue,
			"Ed25519 public key is %d bytes, must be %d", len(key), ed25519.PublicKeySize)
	}

	return bytes.Clone(key), nil
}

// PublicKeyOf checks an Ed25519 private key and returns its public half.
func PublicKeyOf(key ed25519.PrivateKey) (ed25519.PublicKey, error) {
	private, err := ClonePrivateKey(key)
	if err != nil {
		return nil, err
	}

	return ed25519.PublicKey(private[ed25519.PrivateKeySize-ed25519.PublicKeySize:]), nil
}
