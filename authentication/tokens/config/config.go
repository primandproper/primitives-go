// Package tokenscfg selects and builds a tokens.IssuerVerifier or a
// tokens.Verifier from configuration, as JWT or as PASETO.
//
// Each format comes in a symmetric form, ProviderJWT and ProviderPASETO, where the
// key that checks a token also mints it, and an asymmetric one, ProviderJWTEdDSA
// and ProviderPASETOPublic, where checking takes only a public key. Where one
// service mints and others only check, choose an asymmetric provider: the first is
// built from Config by NewTokenIssuer, and the rest from VerifierConfig by
// NewTokenVerifier, with no key that can mint.
//
// CurrentKeyID names the key new tokens are minted under. Config holds no keys:
// they are passed to NewTokenIssuer as a tokens.Keyset, preferably one built from a
// secret store. A deployment that injects its keys through the environment instead
// can load them into a KeysConfig, whose Keyset method builds one. A rendered config
// leaves those keys out, unless config.WithSecretsRevealed asks for them.
//
// Rotating a key means adding one to the keyset and then changing CurrentKeyID; see
// the tokens package.
//
// Moving from a symmetric provider to an asymmetric one takes new keys, under new
// IDs. The two kinds differ in length, so the old ones are refused.
package tokenscfg

import (
	"context"
	"crypto/ed25519"
	"slices"

	"github.com/primandproper/primitives-go/v3/authentication/tokens"
	"github.com/primandproper/primitives-go/v3/authentication/tokens/jwt"
	"github.com/primandproper/primitives-go/v3/authentication/tokens/paseto"
	"github.com/primandproper/primitives-go/v3/config/cfgnorm"
	"github.com/primandproper/primitives-go/v3/errors"

	validation "github.com/go-ozzo/ozzo-validation/v4"
)

const (
	// ProviderJWT represents JWT signed with HS256, a shared secret.
	ProviderJWT = "jwt"
	// ProviderPASETO represents PASETO v4.local, encrypted under a shared secret.
	ProviderPASETO = "paseto"
	// ProviderJWTEdDSA represents JWT signed with an Ed25519 private key.
	ProviderJWTEdDSA = "jwt_eddsa"
	// ProviderPASETOPublic represents PASETO v4.public, signed with an Ed25519
	// private key.
	ProviderPASETOPublic = "paseto_public"
)

type (
	// Config is the configuration structure.
	Config struct {
		Provider string `env:"PROVIDER" json:"provider,omitempty" yaml:"provider,omitempty"`
		Issuer   string `env:"ISSUER"   json:"issuer,omitempty"   yaml:"issuer,omitempty"`
		Audience string `env:"AUDIENCE" json:"audience,omitempty" yaml:"audience,omitempty"`
		// CurrentKeyID names the key new tokens are minted under. It has to be
		// one of the keys supplied to NewTokenIssuer, and it is required:
		// rotation works by changing this value, so there is no sensible default
		// and inferring one would make the choice invisible.
		CurrentKeyID string `env:"CURRENT_KEY_ID" json:"currentKeyID,omitempty" yaml:"currentKeyID,omitempty"`
	}

	// VerifierConfig is the configuration of a service that checks tokens and does
	// not mint them. It names no current key, because only minting uses one.
	VerifierConfig struct {
		// Provider has to be an asymmetric one, and the one the issuer uses. With
		// a symmetric provider the key that checks tokens can mint them, so there
		// is no verify-only form of it to build.
		Provider string `env:"PROVIDER" json:"provider,omitempty" yaml:"provider,omitempty"`
		// Issuer and Audience are the values the issuer was configured with.
		Issuer   string `env:"ISSUER"   json:"issuer,omitempty"   yaml:"issuer,omitempty"`
		Audience string `env:"AUDIENCE" json:"audience,omitempty" yaml:"audience,omitempty"`
	}
)

var (
	// providers are every provider NewTokenIssuer implements. Validation reads it
	// too.
	providers = []string{ProviderJWT, ProviderPASETO, ProviderJWTEdDSA, ProviderPASETOPublic}

	// verifierProviders are the same for NewTokenVerifier.
	verifierProviders = []string{ProviderJWTEdDSA, ProviderPASETOPublic}
)

// signingKeyLength is how many bytes every key must be for a symmetric provider.
// PASETO takes nothing else. JWT would accept a longer key, and holding it to the
// same length is what lets a deployment change between the two without changing
// keys.
const signingKeyLength = 32

var (
	_ validation.ValidatableWithContext = (*Config)(nil)
	_ validation.ValidatableWithContext = (*VerifierConfig)(nil)
)

// ValidateWithContext validates a Config.
func (cfg *Config) ValidateWithContext(ctx context.Context) error {
	return validation.ValidateStructWithContext(
		ctx,
		cfg,
		validation.Field(&cfg.Provider, validation.Required, knownProvider(providers, "token issuer provider")),
		validation.Field(&cfg.Issuer, validation.Required),
		validation.Field(&cfg.Audience, validation.Required),
		validation.Field(&cfg.CurrentKeyID, validation.Required),
	)
}

// ValidateWithContext validates a VerifierConfig.
func (cfg *VerifierConfig) ValidateWithContext(ctx context.Context) error {
	return validation.ValidateStructWithContext(
		ctx,
		cfg,
		validation.Field(&cfg.Provider, validation.Required, knownProvider(verifierProviders, "token verifier provider")),
		validation.Field(&cfg.Issuer, validation.Required),
		validation.Field(&cfg.Audience, validation.Required),
	)
}

// knownProvider is the rule that a provider is one of known.
//
// It is checked normalized, matching dispatch: validating the raw string rejected
// "JWT" and " paseto " while NewTokenIssuer built them.
func knownProvider(known []string, subject string) validation.Rule {
	return validation.By(func(value any) error {
		provider, ok := value.(string)
		if !ok || !slices.Contains(known, cfgnorm.Provider(provider)) {
			return errors.Wrapf(errors.ErrUnknownProvider, "%s %q", subject, provider)
		}

		return nil
	})
}

// NewTokenIssuer builds the configured issuer over keys, minting under
// cfg.CurrentKeyID and verifying under any of them.
//
// What a key is depends on the provider, and every key in keys must be right for
// it, not only the current one. For ProviderJWT and ProviderPASETO it is 32 secret
// bytes. For ProviderJWTEdDSA and ProviderPASETOPublic it is the 64 bytes of an
// ed25519.PrivateKey, converted with tokens.SigningKey(key). The 32-byte seed
// alone is refused, since it cannot be told apart from a public key or a symmetric
// one, and using either as a seed would sign with a key other services hold.
//
// It takes a context so that the config it is handed goes through the same
// ValidateWithContext a composition root would run.
//
// Each provider is built into a variable and returned only once its error is
// known to be nil. The provider constructors return their own concrete types,
// so returning one straight through would convert a nil *jwt.Issuer into a
// non-nil tokens.IssuerVerifier on the error path, and a caller testing the
// result against nil would find an issuer that panics on first use.
//
// It is a free function and not also a method on Config, and it lives here
// beside the config rather than in do.go: a DI file registers what a package
// builds, it does not hold the building. Two exported names for one behavior
// is two places for a caller to read a different contract.
func NewTokenIssuer(ctx context.Context, cfg *Config, keys tokens.Keyset, opts ...Option) (tokens.IssuerVerifier, error) {
	o := newOptions(opts)

	if cfg == nil {
		return nil, errors.ErrNilInputParameter
	}

	provider, err := cfgnorm.SelectProvider(cfg.Provider, providers, "token issuer provider")
	if err != nil {
		return nil, err
	}

	if err = cfg.ValidateWithContext(ctx); err != nil {
		return nil, errors.Wrap(err, "validating token issuer config")
	}

	keyLength := signingKeyLength
	if slices.Contains(verifierProviders, provider) {
		keyLength = ed25519.PrivateKeySize
	}

	for id, material := range keys {
		if len(material) != keyLength {
			return nil, errors.Wrapf(errors.ErrUnrecognizedInputValue,
				"token signing key %q is %d bytes, must be %d for provider %q", id, len(material), keyLength, provider)
		}
	}

	current := tokens.KeyID(cfg.CurrentKeyID)

	switch provider {
	case ProviderJWT:
		issuer, issuerErr := jwt.NewIssuer(
			cfg.Issuer,
			cfg.Audience,
			current,
			keys,
			jwt.WithLogger(o.logger),
			jwt.WithTracerProvider(o.tracerProvider),
			jwt.WithMetricsProvider(o.metricsProvider),
		)
		if issuerErr != nil {
			return nil, issuerErr
		}

		return issuer, nil
	case ProviderPASETO:
		issuer, issuerErr := paseto.NewIssuer(
			cfg.Issuer,
			cfg.Audience,
			current,
			keys,
			paseto.WithLogger(o.logger),
			paseto.WithTracerProvider(o.tracerProvider),
			paseto.WithMetricsProvider(o.metricsProvider),
		)
		if issuerErr != nil {
			return nil, issuerErr
		}

		return issuer, nil
	case ProviderJWTEdDSA:
		issuer, issuerErr := jwt.NewEdDSAIssuer(
			cfg.Issuer,
			cfg.Audience,
			current,
			privateKeys(keys),
			jwt.WithLogger(o.logger),
			jwt.WithTracerProvider(o.tracerProvider),
			jwt.WithMetricsProvider(o.metricsProvider),
		)
		if issuerErr != nil {
			return nil, issuerErr
		}

		return issuer, nil
	case ProviderPASETOPublic:
		issuer, issuerErr := paseto.NewPublicIssuer(
			cfg.Issuer,
			cfg.Audience,
			current,
			privateKeys(keys),
			paseto.WithLogger(o.logger),
			paseto.WithTracerProvider(o.tracerProvider),
			paseto.WithMetricsProvider(o.metricsProvider),
		)
		if issuerErr != nil {
			return nil, issuerErr
		}

		return issuer, nil
	default:
		return nil, errors.Wrapf(errors.ErrUnknownProvider, "token issuer provider %q", cfg.Provider)
	}
}

// privateKeys is keys as the asymmetric issuers take them.
func privateKeys(keys tokens.Keyset) map[tokens.KeyID]ed25519.PrivateKey {
	out := make(map[tokens.KeyID]ed25519.PrivateKey, len(keys))
	for id, material := range keys {
		out[id] = ed25519.PrivateKey(material)
	}

	return out
}

// NewTokenVerifier builds the configured verifier over keys, which are the public
// halves of the issuer's. Neither what it returns nor the keys it was given can mint.
//
// A symmetric provider is errors.ErrUnknownProvider here. As in NewTokenIssuer,
// each provider's error is checked before its result is narrowed to the interface.
func NewTokenVerifier(ctx context.Context, cfg *VerifierConfig, keys map[tokens.KeyID]ed25519.PublicKey, opts ...Option) (tokens.Verifier, error) {
	o := newOptions(opts)

	if cfg == nil {
		return nil, errors.ErrNilInputParameter
	}

	provider, err := cfgnorm.SelectProvider(cfg.Provider, verifierProviders, "token verifier provider")
	if err != nil {
		return nil, err
	}

	if err = cfg.ValidateWithContext(ctx); err != nil {
		return nil, errors.Wrap(err, "validating token verifier config")
	}

	switch provider {
	case ProviderJWTEdDSA:
		verifier, verifierErr := jwt.NewEdDSAVerifier(
			cfg.Issuer,
			cfg.Audience,
			keys,
			jwt.WithLogger(o.logger),
			jwt.WithTracerProvider(o.tracerProvider),
			jwt.WithMetricsProvider(o.metricsProvider),
		)
		if verifierErr != nil {
			return nil, verifierErr
		}

		return verifier, nil
	case ProviderPASETOPublic:
		verifier, verifierErr := paseto.NewPublicVerifier(
			cfg.Issuer,
			cfg.Audience,
			keys,
			paseto.WithLogger(o.logger),
			paseto.WithTracerProvider(o.tracerProvider),
			paseto.WithMetricsProvider(o.metricsProvider),
		)
		if verifierErr != nil {
			return nil, verifierErr
		}

		return verifier, nil
	default:
		return nil, errors.Wrapf(errors.ErrUnknownProvider, "token verifier provider %q", cfg.Provider)
	}
}
