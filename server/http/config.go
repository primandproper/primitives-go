package http

import (
	"context"
	"time"

	"github.com/primandproper/primitives-go/v3/config"

	validation "github.com/go-ozzo/ozzo-validation/v4"
)

// DefaultShutdownTimeout is how long Serve lets in-flight requests finish once
// its context is done, when Config.ShutdownTimeout is unset.
const DefaultShutdownTimeout = 30 * time.Second

type (
	// Config describes the settings pertinent to the HTTP serving portion of the service.
	Config struct {
		_ struct{} `json:"-" yaml:"-"`

		// AppleAppSiteAssociation, when populated, causes the server to serve the
		// apple-app-site-association file at AppleAppSiteAssociationPath.
		AppleAppSiteAssociation *AppleAppSiteAssociationConfig `env:",init" envPrefix:"APPLE_APP_SITE_ASSOCIATION_" json:"appleAppSiteAssociation,omitempty" yaml:"appleAppSiteAssociation,omitempty"`

		SSLCertificateFile    string          `env:"SSL_CERTIFICATE_FILEPATH"     json:"sslCertificate,omitempty"    yaml:"sslCertificate,omitempty"`
		SSLCertificateKeyFile string          `env:"SSL_CERTIFICATE_KEY_FILEPATH" json:"sslCertificateKey,omitempty" yaml:"sslCertificateKey,omitempty"`
		StartupDeadline       config.Duration `env:"STARTUP_DEADLINE"             json:"startupDeadline,omitempty"   yaml:"startupDeadline,omitempty"`
		ReadTimeout           config.Duration `env:"READ_TIMEOUT"                 json:"readTimeout,omitempty"       yaml:"readTimeout,omitempty"`
		WriteTimeout          config.Duration `env:"WRITE_TIMEOUT"                json:"writeTimeout,omitempty"      yaml:"writeTimeout,omitempty"`
		IdleTimeout           config.Duration `env:"IDLE_TIMEOUT"                 json:"idleTimeout,omitempty"       yaml:"idleTimeout,omitempty"`
		// ShutdownTimeout bounds the drain Serve begins when its context is done.
		// Unset, it takes DefaultShutdownTimeout. An explicit Shutdown is bounded
		// by the context it is given instead.
		ShutdownTimeout config.Duration `env:"SHUTDOWN_TIMEOUT" json:"shutdownTimeout,omitempty" yaml:"shutdownTimeout,omitempty"`
		Port            uint16          `env:"PORT"             json:"port,omitempty"            yaml:"port,omitempty"`
	}
)

var _ validation.ValidatableWithContext = (*Config)(nil)

// WithDefaults returns a copy of cfg with every unset field given its default.
// It never modifies cfg.
//
// Port and StartupDeadline are left alone, because zero is a setting for both.
func (cfg Config) WithDefaults() Config {
	if cfg.ReadTimeout == 0 {
		cfg.ReadTimeout = config.Duration(readTimeout)
	}

	if cfg.WriteTimeout == 0 {
		cfg.WriteTimeout = config.Duration(writeTimeout)
	}

	if cfg.IdleTimeout == 0 {
		cfg.IdleTimeout = config.Duration(idleTimeout)
	}

	if cfg.ShutdownTimeout == 0 {
		cfg.ShutdownTimeout = config.Duration(DefaultShutdownTimeout)
	}

	return cfg
}

// ValidateWithContext validates cfg with its defaults applied.
//
// Neither Port nor StartupDeadline is Required, because zero is meaningful for
// both: port 0 asks the OS for an ephemeral port, and a zero StartupDeadline
// means the bind is unbounded. They were Required while nothing called this,
// which is how the rules came to reject configurations the server accepts.
//
// The timeouts are checked for sign instead: a negative one is always a
// mistake, and net/http reads it as "no timeout" rather than rejecting it.
func (cfg *Config) ValidateWithContext(ctx context.Context) error {
	resolved := cfg.WithDefaults()

	return validation.ValidateStructWithContext(
		ctx,
		&resolved,
		validation.Field(&resolved.StartupDeadline, validation.Min(time.Duration(0))),
		validation.Field(&resolved.ReadTimeout, validation.Min(time.Duration(0))),
		validation.Field(&resolved.WriteTimeout, validation.Min(time.Duration(0))),
		validation.Field(&resolved.IdleTimeout, validation.Min(time.Duration(0))),
		validation.Field(&resolved.ShutdownTimeout, validation.Min(time.Duration(0))),
		validation.Field(&resolved.AppleAppSiteAssociation),
	)
}
