// Package uploadscfg carries the uploads configuration and hands its object
// storage half to a do injector.
//
// It selects nothing. The backend choice — S3, GCS, R2, Backblaze B2, the
// filesystem, memory — lives in objectstorage.Config, which this package wraps
// and validates rather than restates. What it adds is the envelope the
// environment is parsed into and RegisterStorageConfig, which extracts the inner
// config so consumers depend on that rather than on this one.
package uploadscfg

import (
	"context"

	"github.com/primandproper/primitives-go/v3/uploads/objectstorage"

	validation "github.com/go-ozzo/ozzo-validation/v4"
)

// Config contains settings for the uploads object storage.
type Config struct {
	_ struct{} `json:"-" yaml:"-"`

	Storage objectstorage.Config `envPrefix:"STORAGE_" json:"storageConfig,omitzero" yaml:"storageConfig,omitempty"`
	Debug   bool                 `env:"DEBUG"          json:"debug,omitempty"        yaml:"debug,omitempty"`
}

var _ validation.ValidatableWithContext = (*Config)(nil)

// WithDefaults returns a copy of cfg with its storage config's defaults
// applied. It never modifies cfg.
func (cfg Config) WithDefaults() Config {
	cfg.Storage = cfg.Storage.WithDefaults()

	return cfg
}

// ValidateWithContext validates a Config struct with its defaults applied.
//
// Storage is validated through a validation.By closure because ozzo
// dereferences a struct-value field before checking ValidatableWithContext,
// and objectstorage.Config validates on its pointer, so a bare
// validation.Field(&resolved.Storage) would skip it without an error.
func (cfg *Config) ValidateWithContext(ctx context.Context) error {
	resolved := cfg.WithDefaults()

	return validation.ValidateStructWithContext(ctx, &resolved,
		validation.Field(&resolved.Storage, validation.By(func(any) error {
			return resolved.Storage.ValidateWithContext(ctx)
		})),
	)
}
