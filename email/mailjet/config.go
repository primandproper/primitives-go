package mailjet

import (
	"context"

	"github.com/primandproper/primitives-go/v3/config"

	validation "github.com/go-ozzo/ozzo-validation/v4"
)

type (
	// Config configures Mailjet to send email.
	Config struct {
		APIKey    config.Secret `env:"API_KEY"    json:"publicKey,omitzero" yaml:"publicKey,omitempty"`
		SecretKey config.Secret `env:"SECRET_KEY" json:"secretKey,omitzero" yaml:"secretKey,omitempty"`
	}
)

var _ validation.ValidatableWithContext = (*Config)(nil)

// ValidateWithContext validates a Config struct.
func (s *Config) ValidateWithContext(ctx context.Context) error {
	return validation.ValidateStructWithContext(ctx, s,
		validation.Field(&s.APIKey, validation.Required),
		validation.Field(&s.SecretKey, validation.Required),
	)
}
