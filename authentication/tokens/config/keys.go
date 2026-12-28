package tokenscfg

import (
	"context"

	"github.com/primandproper/primitives-go/v3/authentication/tokens"
	"github.com/primandproper/primitives-go/v3/errors"
	"github.com/primandproper/primitives-go/v3/internal/keymaterial"

	validation "github.com/go-ozzo/ozzo-validation/v4"
)

// KeysConfig holds key material by key ID, for a deployment that configures its
// keys rather than reading them from a secret store. Config still names which of
// them is current.
type KeysConfig struct {
	// Keys is every key tokens may be verified under, by key ID, each in base64:
	// the standard or the URL alphabet, with or without padding. A
	// map[string]config.Secret is assignable to it.
	//
	// In a file it is a map, {"k1": "<base64>", "k2": "<base64>"}. In the
	// environment it is spelled "k1:<base64>,k2:<base64>", so a key ID containing
	// a colon or a comma can only be used from a file or in code, and so can one with
	// space at either end, which the environment form drops. A variable that is set
	// replaces the file's keys rather than adding to them. A repeated key ID is an
	// error in either form.
	//
	// What the bytes of a key are depends on the provider; see NewTokenIssuer.
	Keys keymaterial.Keys `env:"KEYS" json:"keys,omitempty" yaml:"keys,omitempty"`
}

var _ validation.ValidatableWithContext = (*KeysConfig)(nil)

// ValidateWithContext validates a KeysConfig: it is valid if Keyset builds one.
func (cfg *KeysConfig) ValidateWithContext(context.Context) error {
	_, err := cfg.Keyset()

	return err
}

// Keyset decodes the configured keys.
//
// No keys at all, an empty key and one that is not base64 are errors, which name
// the key's ID and never show any of the key. A key's length, and whether the
// current key is among them, are for NewTokenIssuer to check.
func (cfg *KeysConfig) Keyset() (tokens.Keyset, error) {
	if cfg == nil {
		return nil, errors.ErrNilInputParameter
	}

	keys, err := keymaterial.Decode[tokens.KeyID, tokens.SigningKey](cfg.Keys)
	if err != nil {
		return nil, errors.Wrap(err, "token signing keyset")
	}

	return keys, nil
}
