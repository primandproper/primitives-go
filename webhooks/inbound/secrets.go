package inbound

import (
	"context"

	"github.com/primandproper/primitives-go/v3/cryptography/hashing"
	"github.com/primandproper/primitives-go/v3/cryptography/hashing/hmac"
	"github.com/primandproper/primitives-go/v3/cryptography/requestsigning"
	platformerrors "github.com/primandproper/primitives-go/v3/errors"
	"github.com/primandproper/primitives-go/v3/secrets"
)

// secretSource is what WithSecretSource was given, held until a constructor can
// report what is wrong with it.
type secretSource struct {
	source       secrets.SecretSource
	currentName  string
	previousName string
}

// signingKeys is where a verifier gets the secrets it checks a signature under:
// a list fixed at construction, or a source read on every call.
type signingKeys struct {
	source    requestsigning.KeySource
	newHasher func(key []byte) *hmac.Hasher
	fixed     []hashing.Hasher
}

// signingKeys resolves the configured secrets to something a verifier can ask
// for hashers, refusing a configuration that holds no secret.
func (c *verifierConfig) signingKeys(primary string, newHasher func(key []byte) *hmac.Hasher) (*signingKeys, error) {
	if c.secretSource != nil {
		source, err := requestsigning.NewSecretKeySource(c.secretSource.source, c.secretSource.currentName, c.secretSource.previousName)
		if err != nil {
			return nil, err
		}

		return &signingKeys{source: source, newHasher: newHasher}, nil
	}

	held := c.secretsWith(primary)
	if len(held) == 0 {
		return nil, ErrNoSecret
	}

	fixed := make([]hashing.Hasher, 0, len(held))
	for _, key := range held {
		fixed = append(fixed, newHasher([]byte(key)))
	}

	return &signingKeys{fixed: fixed}, nil
}

// hashers returns one hasher per secret in force right now.
func (k *signingKeys) hashers(ctx context.Context) ([]hashing.Hasher, error) {
	if k.source == nil {
		return k.fixed, nil
	}

	keyring, err := k.source.Keyring(ctx)
	if err != nil {
		return nil, platformerrors.Join(ErrSecretUnavailable, err)
	}

	// Keys leaves out an empty previous secret. An HMAC under an empty key is
	// one anybody can compute.
	keys := keyring.Keys()

	resolved := make([]hashing.Hasher, 0, len(keys))
	for _, key := range keys {
		resolved = append(resolved, k.newHasher(key))
	}

	return resolved, nil
}
