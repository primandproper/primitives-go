package pyroscope

import (
	"context"
	"time"

	"github.com/primandproper/primitives-go/v3/internal/duration"
	"github.com/primandproper/primitives-go/v3/internal/secret"

	validation "github.com/go-ozzo/ozzo-validation/v4"
)

// DefaultUploadRate is how often the agent ships profiles when the operator
// did not say.
const DefaultUploadRate = 15 * time.Second

// Config holds Pyroscope-specific profiling configuration. An unset
// UploadRate is DefaultUploadRate.
//
// InsecureSkipVerify keeps TLS and skips verifying the server's certificate. It
// is not the OTLP configs' Insecure, which sends plaintext.
type Config struct {
	Tags               map[string]string `env:"-"                    json:"tags,omitempty"               yaml:"tags,omitempty"`
	ServerAddress      string            `env:"SERVER_ADDRESS"       json:"serverAddress,omitempty"      yaml:"serverAddress,omitempty"`
	BasicAuthUser      string            `env:"BASIC_AUTH_USER"      json:"basicAuthUser,omitempty"      yaml:"basicAuthUser,omitempty"`
	BasicAuthPassword  secret.Secret     `env:"BASIC_AUTH_PASSWORD"  json:"basicAuthPassword,omitzero"   yaml:"basicAuthPassword,omitempty"`
	UploadRate         duration.Duration `env:"UPLOAD_RATE"          json:"uploadRate,omitempty"         yaml:"uploadRate,omitempty"`
	InsecureSkipVerify bool              `env:"INSECURE_SKIP_VERIFY" json:"insecureSkipVerify,omitempty" yaml:"insecureSkipVerify,omitempty"`
	EnableMutexProfile bool              `env:"ENABLE_MUTEX_PROFILE" json:"enableMutexProfile,omitempty" yaml:"enableMutexProfile,omitempty"`
	EnableBlockProfile bool              `env:"ENABLE_BLOCK_PROFILE" json:"enableBlockProfile,omitempty" yaml:"enableBlockProfile,omitempty"`
}

var _ validation.ValidatableWithContext = (*Config)(nil)

// WithDefaults returns a copy of c with every unset field given its default.
// It never modifies c; the Tags map is shared with c, and not written.
func (c Config) WithDefaults() Config {
	if c.UploadRate == 0 {
		c.UploadRate = duration.Duration(DefaultUploadRate)
	}

	return c
}

// ValidateWithContext validates the config struct with its defaults applied.
func (c *Config) ValidateWithContext(ctx context.Context) error {
	resolved := c.WithDefaults()

	return validation.ValidateStructWithContext(ctx, &resolved,
		validation.Field(&resolved.ServerAddress, validation.Required),
		validation.Field(&resolved.UploadRate, validation.Min(time.Duration(1))),
	)
}
