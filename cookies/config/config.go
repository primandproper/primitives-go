// Package cookiescfg builds the key ring cookies are encrypted with from
// configuration, and registers it and a cookies.Manager with a do injector.
//
// EncryptorConfig configures the ring, a cookies.Encryptor, and is opt-in. An
// application that would rather build its ring from a secret store registers that
// one in place of calling RegisterEncryptor:
//
//	do.ProvideValue[cookies.Encryptor](i, ring)
//
// The manager's own settings are cookies.Config, which lives beside it in the
// cookies package: there is one cookie manager rather than a provider to select.
package cookiescfg

import (
	"context"

	"github.com/primandproper/primitives-go/v3/cookies"
	encryptioncfg "github.com/primandproper/primitives-go/v3/cryptography/encryption/config"
	perrors "github.com/primandproper/primitives-go/v3/errors"

	validation "github.com/go-ozzo/ozzo-validation/v4"
)

// EncryptorConfig is the key ring cookies are encrypted with. It is separate from
// the ring everything else uses, because cookie keys can be dropped once the
// cookies under them expire.
//
// Its two halves read as one flat block: PROVIDER, CURRENT_KEY_ID, KEY_PROVIDERS
// and KEYS in the environment, and the matching keys in a file. An application
// that holds another encryptioncfg.Config gives one of them an envPrefix.
type EncryptorConfig struct {
	encryptioncfg.KeysConfig `yaml:",inline"`
	encryptioncfg.Config     `yaml:",inline"`
}

var _ validation.ValidatableWithContext = (*EncryptorConfig)(nil)

// ValidateWithContext validates both halves of an EncryptorConfig. Whether the
// keys the first half names are among those the second holds is for NewEncryptor
// to check.
func (cfg *EncryptorConfig) ValidateWithContext(ctx context.Context) error {
	if err := cfg.Config.ValidateWithContext(ctx); err != nil {
		return err
	}

	return cfg.KeysConfig.ValidateWithContext(ctx)
}

// NewEncryptor builds the key ring cfg describes.
func NewEncryptor(ctx context.Context, cfg *EncryptorConfig, opts ...Option) (cookies.Encryptor, error) {
	if cfg == nil {
		return nil, perrors.Wrap(perrors.ErrNilInputParameter, "cookie encryptor config")
	}

	keys, err := cfg.Keyset()
	if err != nil {
		return nil, perrors.Wrap(err, "cookie encryptor")
	}

	o := newOptions(opts)

	ring, err := encryptioncfg.NewKeyring(ctx, &cfg.Config, keys,
		encryptioncfg.WithLogger(o.logger),
		encryptioncfg.WithTracerProvider(o.tracerProvider),
		encryptioncfg.WithMetricsProvider(o.metricsProvider),
	)
	if err != nil {
		return nil, perrors.Wrap(err, "cookie encryptor")
	}

	return ring, nil
}
