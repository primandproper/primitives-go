package sendgrid

import (
	"context"

	"github.com/primandproper/primitives-go/v3/config"

	validation "github.com/go-ozzo/ozzo-validation/v4"
)

type (
	// Config configures SendGrid to send email.
	Config struct {
		APIToken config.Secret `env:"API_TOKEN" json:"apiToken,omitzero" yaml:"apiToken,omitempty"`
	}
)

var _ validation.ValidatableWithContext = (*Config)(nil)

// ValidateWithContext validates a Config struct.
func (cfg *Config) ValidateWithContext(ctx context.Context) error {
	return validation.ValidateStructWithContext(ctx, cfg,
		validation.Field(&cfg.APIToken, validation.Required),
	)
}
