package launchdarkly

import (
	"context"
	"time"

	"github.com/primandproper/primitives-go/v3/config"

	validation "github.com/go-ozzo/ozzo-validation/v4"
)

// DefaultInitTimeout is how long NewFeatureFlagManager waits for LaunchDarkly's
// first flag payload when Config.InitTimeout is unset.
const DefaultInitTimeout = 5 * time.Second

type (
	Config struct {
		SDKKey      config.Secret   `env:"SDK_KEY"      json:"sdkKey,omitzero"       yaml:"sdkKey,omitempty"`
		InitTimeout config.Duration `env:"INIT_TIMEOUT" json:"initTimeout,omitempty" yaml:"initTimeout,omitempty"`
	}
)

var _ validation.ValidatableWithContext = (*Config)(nil)

// WithDefaults returns a copy of cfg with an unset InitTimeout given
// DefaultInitTimeout. It never modifies cfg. Only an unset (zero) timeout is
// defaulted; a negative one is left for ValidateWithContext to refuse.
func (cfg Config) WithDefaults() Config {
	if cfg.InitTimeout == 0 {
		cfg.InitTimeout = config.Duration(DefaultInitTimeout)
	}

	return cfg
}

// ValidateWithContext validates cfg with its defaults applied.
//
// SDKKey is required: the client cannot reach LaunchDarkly without one, and an
// empty key would otherwise reach the SDK and report every flag as its default,
// which is indistinguishable from the flags genuinely being off. A negative
// InitTimeout is refused rather than treated as unset.
func (cfg *Config) ValidateWithContext(ctx context.Context) error {
	resolved := cfg.WithDefaults()

	return validation.ValidateStructWithContext(ctx, &resolved,
		validation.Field(&resolved.SDKKey, validation.Required),
		validation.Field(&resolved.InitTimeout, validation.Min(time.Duration(1))),
	)
}
