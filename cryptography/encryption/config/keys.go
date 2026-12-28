package encryptioncfg

import (
	"context"

	"github.com/primandproper/primitives-go/v3/cryptography/encryption"
	perrors "github.com/primandproper/primitives-go/v3/errors"
	"github.com/primandproper/primitives-go/v3/internal/keymaterial"

	validation "github.com/go-ozzo/ozzo-validation/v4"
)

// KeysConfig holds key material by key ID, for a deployment that configures its
// keys rather than reading them from a secret store. Config still names which of
// them is current.
type KeysConfig struct {
	// Keys is every key the ring should hold, by key ID, each in base64: the
	// standard or the URL alphabet, with or without padding. A
	// map[string]config.Secret is assignable to it.
	//
	// In a file it is a map, {"k1": "<base64>", "k2": "<base64>"}. In the
	// environment it is spelled "k1:<base64>,k2:<base64>", so a key ID containing
	// a colon or a comma can only be used from a file or in code, and so can one with
	// space at either end, which the environment form drops. A variable that is set
	// replaces the file's keys rather than adding to them. A repeated key ID is an
	// error in either form.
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
// current key is among them, are for NewKeyring to check.
func (cfg *KeysConfig) Keyset() (encryption.Keyset, error) {
	if cfg == nil {
		return nil, perrors.ErrNilInputParameter
	}

	keys, err := keymaterial.Decode[encryption.KeyID, encryption.MasterKey](cfg.Keys)
	if err != nil {
		return nil, perrors.Wrap(err, "encryption keyset")
	}

	return keys, nil
}
