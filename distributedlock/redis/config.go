package redis

import (
	"context"

	"github.com/primandproper/primitives-go/v3/config"
	"github.com/primandproper/primitives-go/v3/errors"

	validation "github.com/go-ozzo/ozzo-validation/v4"
)

// DefaultKeyPrefix is the KeyPrefix of a config that names none.
const DefaultKeyPrefix = "lock:"

// Config configures a Redis-backed distributed locker.
type Config struct {
	Username string        `env:"USERNAME" json:"username,omitempty" yaml:"username,omitempty"`
	Password config.Secret `env:"PASSWORD" json:"password,omitzero"  yaml:"password,omitempty"`
	// KeyPrefix is prepended to every lock key. It defaults to
	// DefaultKeyPrefix.
	KeyPrefix string   `env:"KEY_PREFIX" json:"keyPrefix,omitempty" yaml:"keyPrefix,omitempty"`
	Addresses []string `env:"ADDRESSES"  json:"addresses,omitempty" yaml:"addresses,omitempty"`
	// Cluster declares that Addresses reaches a Redis Cluster. Two or more
	// addresses already imply one; set it when a cluster is reached through a
	// single address, where Acquire otherwise fails with CROSSSLOT.
	Cluster bool `env:"CLUSTER" json:"cluster,omitempty" yaml:"cluster,omitempty"`
}

var _ validation.ValidatableWithContext = (*Config)(nil)

// WithDefaults returns a copy of cfg with every unset field given its default.
// It never modifies cfg.
func (cfg Config) WithDefaults() Config {
	if cfg.KeyPrefix == "" {
		cfg.KeyPrefix = DefaultKeyPrefix
	}

	return cfg
}

// ValidateWithContext validates cfg with its defaults applied.
func (cfg *Config) ValidateWithContext(ctx context.Context) error {
	if cfg == nil {
		return errors.ErrNilInputParameter
	}

	resolved := cfg.WithDefaults()

	return validation.ValidateStructWithContext(ctx, &resolved,
		validation.Field(&resolved.Addresses, validation.Required, validation.Length(1, 0)),
	)
}
