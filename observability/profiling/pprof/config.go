package pprof

import (
	"context"

	validation "github.com/go-ozzo/ozzo-validation/v4"
)

const (
	// DefaultPort is the default port for the pprof HTTP server.
	DefaultPort = 6060
)

// Config holds pprof-specific profiling configuration. An unset Port is
// DefaultPort.
type Config struct {
	Port               uint16 `env:"PORT"                 json:"port,omitempty"               yaml:"port,omitempty"`
	EnableMutexProfile bool   `env:"ENABLE_MUTEX_PROFILE" json:"enableMutexProfile,omitempty" yaml:"enableMutexProfile,omitempty"`
	EnableBlockProfile bool   `env:"ENABLE_BLOCK_PROFILE" json:"enableBlockProfile,omitempty" yaml:"enableBlockProfile,omitempty"`
}

var _ validation.ValidatableWithContext = (*Config)(nil)

// WithDefaults returns a copy of c with every unset field given its default.
// It never modifies c.
func (c Config) WithDefaults() Config {
	if c.Port == 0 {
		c.Port = DefaultPort
	}

	return c
}

// ValidateWithContext validates the config struct with its defaults applied.
func (c *Config) ValidateWithContext(ctx context.Context) error {
	resolved := c.WithDefaults()

	return validation.ValidateStructWithContext(ctx, &resolved,
		validation.Field(&resolved.Port, validation.Min(uint16(1)), validation.Max(uint16(65535))),
	)
}
