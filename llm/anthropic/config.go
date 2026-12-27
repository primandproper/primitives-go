package anthropic

import (
	"context"

	"github.com/primandproper/primitives-go/v3/config"

	validation "github.com/go-ozzo/ozzo-validation/v4"
)

// Config configures the Anthropic LLM provider.
//
// Timeout bounds each request from sending it to reading the last byte of the
// response, so for Stream it bounds the whole stream and has to be long enough
// for the longest one. Exceeding it matches context.DeadlineExceeded. Unset, a
// Completion is bounded at ten minutes and a stream only by its context.
type Config struct {
	APIKey       config.Secret   `env:"API_KEY"       json:"apiKey,omitzero"        yaml:"apiKey,omitempty"`
	BaseURL      string          `env:"BASE_URL"      json:"baseURL,omitempty"      yaml:"baseURL,omitempty"`
	DefaultModel string          `env:"DEFAULT_MODEL" json:"defaultModel,omitempty" yaml:"defaultModel,omitempty"`
	Timeout      config.Duration `env:"TIMEOUT"       json:"timeout,omitempty"      yaml:"timeout,omitempty"`
}

var _ validation.ValidatableWithContext = (*Config)(nil)

// ValidateWithContext validates the config.
func (c *Config) ValidateWithContext(ctx context.Context) error {
	return validation.ValidateStructWithContext(ctx, c,
		validation.Field(&c.APIKey, validation.Required),
	)
}
