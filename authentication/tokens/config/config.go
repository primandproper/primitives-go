// Package tokenscfg selects and builds a tokens.IssuerVerifier from
// configuration: either the JWT issuer or the PASETO one.
//
// CurrentKeyID names the key new tokens are minted under. The keys themselves are
// not configuration: they are passed to NewTokenIssuer as a tokens.Keyset, so
// they come from a secret store rather than a config file. Rotating a key means
// adding one to the keyset and then changing CurrentKeyID; see the tokens package.
package tokenscfg

import (
	"context"
	"slices"

	"github.com/primandproper/primitives-go/v3/authentication/tokens"
	"github.com/primandproper/primitives-go/v3/authentication/tokens/jwt"
	"github.com/primandproper/primitives-go/v3/authentication/tokens/paseto"
	"github.com/primandproper/primitives-go/v3/config/cfgnorm"
	"github.com/primandproper/primitives-go/v3/errors"

	validation "github.com/go-ozzo/ozzo-validation/v4"
)

const (
	// ProviderJWT represents JWT.
	ProviderJWT = "jwt"
	// ProviderPASETO represents PASETO.
	ProviderPASETO = "paseto"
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
)

// providers are every provider this package implements. Validation and
// NewTokenIssuer both read it.
var providers = []string{ProviderJWT, ProviderPASETO}

// signingKeyLength is how many bytes every key must be, whichever provider is
// configured. PASETO takes nothing else. JWT would accept a longer key, and
// holding it to the same length is what lets a deployment change provider without
// changing keys.
const signingKeyLength = 32

var _ validation.ValidatableWithContext = (*Config)(nil)

// ValidateWithContext validates a Config.
func (cfg *Config) ValidateWithContext(ctx context.Context) error {
	return validation.ValidateStructWithContext(
		ctx,
		cfg,
		validation.Field(&cfg.Provider, validation.Required, validation.By(func(any) error {
			// Checked normalized, matching dispatch: validating the raw string
			// rejected "JWT" and " paseto " while NewTokenIssuer built them.
			if !slices.Contains(providers, cfgnorm.Provider(cfg.Provider)) {
				return errors.Wrapf(errors.ErrUnknownProvider, "token issuer provider %q", cfg.Provider)
			}

			return nil
		})),
		validation.Field(&cfg.Issuer, validation.Required),
		validation.Field(&cfg.Audience, validation.Required),
		validation.Field(&cfg.CurrentKeyID, validation.Required),
	)
}

// NewTokenIssuer builds the configured issuer over keys, minting under
// cfg.CurrentKeyID and verifying under any of them. Every key in keys must be 32
// bytes, not only the current one.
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

	for id, material := range keys {
		if len(material) != signingKeyLength {
			return nil, errors.Wrapf(errors.ErrUnrecognizedInputValue,
				"token signing key %q is %d bytes, must be %d", id, len(material), signingKeyLength)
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
	default:
		return nil, errors.Wrapf(errors.ErrUnknownProvider, "token issuer provider %q", cfg.Provider)
	}
}
