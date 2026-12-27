package pprof

import (
	"context"

	validation "github.com/go-ozzo/ozzo-validation/v4"
)

const (
	// DefaultAddress is the address the pprof HTTP server listens on by default:
	// loopback, so that nothing off the host can reach it.
	DefaultAddress = "127.0.0.1"
	// DefaultPort is the default port for the pprof HTTP server.
	DefaultPort = 6060
)

// Config holds pprof-specific profiling configuration. An unset Address is
// DefaultAddress and an unset Port is DefaultPort.
//
// Address is the host or IP to listen on, without a port. The endpoint is
// unauthenticated, so anything but a loopback address, "0.0.0.0" for every
// interface included, exposes it to whoever can reach that address.
type Config struct {
	Address            string `env:"ADDRESS"              json:"address,omitempty"            yaml:"address,omitempty"`
	Port               uint16 `env:"PORT"                 json:"port,omitempty"               yaml:"port,omitempty"`
	EnableMutexProfile bool   `env:"ENABLE_MUTEX_PROFILE" json:"enableMutexProfile,omitempty" yaml:"enableMutexProfile,omitempty"`
	EnableBlockProfile bool   `env:"ENABLE_BLOCK_PROFILE" json:"enableBlockProfile,omitempty" yaml:"enableBlockProfile,omitempty"`
}

var _ validation.ValidatableWithContext = (*Config)(nil)

// WithDefaults returns a copy of c with every unset field given its default.
// It never modifies c.
func (c Config) WithDefaults() Config {
	if c.Address == "" {
		c.Address = DefaultAddress
	}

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
