// Package encryptioncfg builds an encryption keyring over a caller-supplied
// encryption.Keyset.
//
// Provider names the cipher for every key in the ring, except the ones
// KeyProviders gives a cipher of their own. That exception is how a deployment
// moves between algorithms: a ciphertext names its key and the key determines its
// cipher, so a key under the new algorithm is added, made current, and the old
// one retired once nothing names it. A deployment staying on one algorithm leaves
// KeyProviders empty.
//
// CurrentKeyID names the key new ciphertexts are written under and is required:
// rotation works by changing it, so inferring a default would make the choice
// invisible at the moment it matters most.
//
// Config holds no keys, and the keyset is preferably built from a secret store. A
// deployment that injects its keys through the environment instead can load them
// into a KeysConfig, whose Keyset method builds one. A rendered config leaves those
// keys out, unless config.WithSecretsRevealed asks for them.
package encryptioncfg

import (
	"context"
	"maps"
	"slices"
	"strings"

	"github.com/primandproper/primitives-go/v3/cryptography/encryption"
	"github.com/primandproper/primitives-go/v3/cryptography/encryption/aes"
	"github.com/primandproper/primitives-go/v3/cryptography/encryption/xchacha"
	perrors "github.com/primandproper/primitives-go/v3/errors"

	validation "github.com/go-ozzo/ozzo-validation/v4"
)

const (
	// ProviderAES is the AES-256-GCM encryption provider.
	ProviderAES = "aes"
	// ProviderXChaCha is the XChaCha20-Poly1305 encryption provider.
	ProviderXChaCha = "xchacha20poly1305"
)

type (
	// Config is the configuration for the encryption keyring.
	Config struct {
		// KeyProviders names the cipher for individual keys, by key ID. A key
		// absent from it uses Provider. Every ID in it has to be one of the keys
		// supplied to NewKeyring. In the environment it is spelled
		// "k2:xchacha20poly1305,k3:aes", so a key ID containing a colon or a
		// comma can only be named from a file or in code.
		//
		// A key's cipher is as permanent as its ID: changing it makes everything
		// already written under that key unreadable. Add a new key instead.
		KeyProviders map[string]string `env:"KEY_PROVIDERS" json:"keyProviders,omitempty" yaml:"keyProviders,omitempty"`
		// Provider names the cipher for every key KeyProviders does not name.
		Provider string `env:"PROVIDER" json:"provider,omitempty" yaml:"provider,omitempty"`
		// CurrentKeyID names the key new ciphertexts are written under. It has
		// to be one of the keys supplied to NewKeyring, and it is required:
		// rotation works by changing this value, so there is no sensible
		// default and inferring one would make the choice invisible.
		CurrentKeyID string `env:"CURRENT_KEY_ID" json:"currentKeyID,omitempty" yaml:"currentKeyID,omitempty"`
	}
)

var _ validation.ValidatableWithContext = (*Config)(nil)

// providers are every provider this package implements. Validation and the
// dispatch switch both read it, so they cannot drift apart.
var providers = []string{ProviderAES, ProviderXChaCha}

// normalize canonicalizes a provider name the way the dispatch switch does.
func normalize(provider string) string {
	return strings.TrimSpace(strings.ToLower(provider))
}

// ValidateWithContext validates a Config struct.
//
// It checks the normalized provider, not the raw string: dispatch lowercases
// and trims, so validating the raw value rejected "AES" and " aes " while the
// factory accepted both.
func (cfg *Config) ValidateWithContext(ctx context.Context) error {
	return validation.ValidateStructWithContext(ctx, cfg,
		validation.Field(&cfg.Provider, validation.Required, validation.By(func(any) error {
			if !slices.Contains(providers, normalize(cfg.Provider)) {
				return perrors.Wrapf(perrors.ErrUnknownProvider, "encryption provider %q", cfg.Provider)
			}

			return nil
		})),
		validation.Field(&cfg.CurrentKeyID, validation.Required),
		validation.Field(&cfg.KeyProviders, validation.By(func(any) error {
			// Sorted so a config with several mistakes reports the same one
			// every time.
			for _, id := range slices.Sorted(maps.Keys(cfg.KeyProviders)) {
				if provider := cfg.KeyProviders[id]; !slices.Contains(providers, normalize(provider)) {
					return perrors.Wrapf(perrors.ErrUnknownProvider, "encryption provider %q for key %q", provider, id)
				}
			}

			return nil
		})),
	)
}

// providerFor returns the provider configured for the key named id.
func (cfg *Config) providerFor(id encryption.KeyID) string {
	if provider, ok := cfg.KeyProviders[string(id)]; ok {
		return provider
	}

	return cfg.Provider
}

// NewKeyring builds an encryption.Keyring over keys, each under the provider
// KeyProviders names for it, or Provider where it names none.
//
// A KeyProviders entry for a key that is not in keys is an error rather than
// ignored: it is most likely a mistyped ID, and the key it was meant for would
// otherwise be built under the wrong algorithm.
func NewKeyring(
	ctx context.Context,
	cfg *Config,
	keys encryption.Keyset,
	opts ...Option,
) (encryption.EncryptorDecryptor, error) {
	if cfg == nil {
		return nil, perrors.ErrNilInputParameter
	}

	if err := cfg.ValidateWithContext(ctx); err != nil {
		return nil, perrors.Wrap(err, "encryption keyring")
	}

	if len(keys) == 0 {
		return nil, encryption.ErrEmptyKeyring
	}

	for _, id := range slices.Sorted(maps.Keys(cfg.KeyProviders)) {
		if _, ok := keys[encryption.KeyID(id)]; !ok {
			return nil, perrors.Newf("encryption keyring: keyProviders names key %q, which is not in the keyset", id)
		}
	}

	o := newOptions(opts)

	ringKeys := make([]encryption.RingKey, 0, len(keys))

	for id, material := range keys {
		cipher, err := newCipher(cfg.providerFor(id), material, o)
		if err != nil {
			return nil, perrors.Wrapf(err, "building cipher for key %q", id)
		}

		ringKeys = append(ringKeys, encryption.RingKey{ID: id, Cipher: cipher})
	}

	// Built into a variable and returned only once err is known to be nil:
	// encryption.NewKeyring hands back a *Keyring, and returning it straight
	// through would make a nil one a non-nil EncryptorDecryptor on the error
	// path — a value a caller's != nil check accepts and the first Encrypt
	// panics on.
	keyring, err := encryption.NewKeyring(
		encryption.KeyID(cfg.CurrentKeyID),
		ringKeys,
		encryption.WithLogger(o.logger),
		encryption.WithTracerProvider(o.tracerProvider),
		encryption.WithMetricsProvider(o.metricsProvider),
	)
	if err != nil {
		return nil, err
	}

	return keyring, nil
}

// newCipher dispatches on the provider resolved for the key it is building.
//
// Each provider is built into a variable and returned only once its error is
// known to be nil. The provider constructors return their own concrete types,
// so `return aes.NewCipher(...)` would convert a nil *aes.Cipher into a non-nil
// encryption.Cipher on the error path.
func newCipher(provider string, material encryption.MasterKey, o *options) (encryption.Cipher, error) {
	switch normalize(provider) {
	case ProviderAES:
		c, err := aes.NewCipher(material, aes.WithLogger(o.logger), aes.WithTracerProvider(o.tracerProvider))
		if err != nil {
			return nil, err
		}

		return c, nil
	case ProviderXChaCha:
		c, err := xchacha.NewCipher(material, xchacha.WithLogger(o.logger), xchacha.WithTracerProvider(o.tracerProvider))
		if err != nil {
			return nil, err
		}

		return c, nil
	default:
		return nil, perrors.Wrapf(perrors.ErrUnknownProvider, "encryption provider %q", provider)
	}
}
