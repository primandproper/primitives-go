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

		// AllowTLS12 lowers the TLS floor from 1.3 to 1.2. It exists for a load
		// balancer that cannot speak TLS 1.3 to its backends, such as an AWS
		// Application Load Balancer with no HTTPS listener on a TLS 1.3 security
		// policy. It cannot be combined with RequirePostQuantumKeyExchange.
		AllowTLS12 bool `env:"ALLOW_TLS12" json:"allowTLS12,omitempty" yaml:"allowTLS12,omitempty"`

		// RequirePostQuantumKeyExchange refuses a TLS client that offers no hybrid
		// post-quantum key exchange, rather than falling back to a classical one.
		// It is for a deployment that controls both ends. Like AllowTLS12 it
		// shapes TLS where it is served, and does not turn TLS on.
		RequirePostQuantumKeyExchange bool `env:"REQUIRE_POST_QUANTUM_KEY_EXCHANGE" json:"requirePostQuantumKeyExchange,omitempty" yaml:"requirePostQuantumKeyExchange,omitempty"`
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
//
// The certificate pair is checked together because Serve uses TLS only when both
// files are named. Supplying one of them looks like TLS was configured and
// serves plaintext, which is the failure worth refusing at startup.
//
// AllowTLS12 and RequirePostQuantumKeyExchange are refused together: the hybrid
// key exchanges are TLS 1.3 only, so no TLS 1.2 client could ever connect.
func (cfg *Config) ValidateWithContext(ctx context.Context) error {
	bothOrNeither := func(other string) validation.Rule {
		return validation.When(other != "", validation.Required)
	}

	resolved := cfg.WithDefaults()

	return validation.ValidateStructWithContext(
		ctx,
		&resolved,
		validation.Field(&resolved.SSLCertificateFile, bothOrNeither(resolved.SSLCertificateKeyFile)),
		validation.Field(&resolved.SSLCertificateKeyFile, bothOrNeither(resolved.SSLCertificateFile)),
		validation.Field(&resolved.StartupDeadline, validation.Min(time.Duration(0))),
		validation.Field(&resolved.ReadTimeout, validation.Min(time.Duration(0))),
		validation.Field(&resolved.WriteTimeout, validation.Min(time.Duration(0))),
		validation.Field(&resolved.IdleTimeout, validation.Min(time.Duration(0))),
		validation.Field(&resolved.ShutdownTimeout, validation.Min(time.Duration(0))),
		validation.Field(&resolved.AllowTLS12, validation.When(resolved.RequirePostQuantumKeyExchange,
			validation.Empty.Error("cannot be combined with requirePostQuantumKeyExchange, whose key exchanges are TLS 1.3 only"))),
		validation.Field(&resolved.AppleAppSiteAssociation),
	)
}
