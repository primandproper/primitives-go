package pusher

import (
	"context"

	"github.com/primandproper/primitives-go/v3/config"

	validation "github.com/go-ozzo/ozzo-validation/v4"
)

// Config holds Pusher async notifier configuration.
//
// API calls go over HTTPS unless Insecure is set. Insecure sends the app key and
// every notification body in the clear, and exists for a local emulator.
type Config struct {
	AppID    string        `env:"APP_ID"   json:"appID,omitempty"    yaml:"appID,omitempty"`
	Key      string        `env:"KEY"      json:"key,omitempty"      yaml:"key,omitempty"`
	Secret   config.Secret `env:"SECRET"   json:"secret,omitzero"    yaml:"secret,omitempty"`
	Cluster  string        `env:"CLUSTER"  json:"cluster,omitempty"  yaml:"cluster,omitempty"`
	Insecure bool          `env:"INSECURE" json:"insecure,omitempty" yaml:"insecure,omitempty"`
}

var _ validation.ValidatableWithContext = (*Config)(nil)

// ValidateWithContext validates a Config struct.
func (cfg *Config) ValidateWithContext(ctx context.Context) error {
	return validation.ValidateStructWithContext(ctx, cfg,
		validation.Field(&cfg.AppID, validation.Required),
		validation.Field(&cfg.Key, validation.Required),
		validation.Field(&cfg.Secret, validation.Required),
		validation.Field(&cfg.Cluster, validation.Required),
	)
}
