package openai

import (
	"context"

	"github.com/primandproper/primitives-go/v3/config"

	validation "github.com/go-ozzo/ozzo-validation/v4"
)

// Config configures the OpenAI LLM provider.
//
// Timeout bounds a Completion from sending it to reading the last byte of the
// response. For Stream it bounds each wait instead: for the response to start,
// and then for every event after that, so a stream that keeps producing is never
// cut off however long it runs, and one that stalls is. Exceeding it matches
// context.DeadlineExceeded. Unset, a Completion is bounded at ten minutes and a
// stream only by its context.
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
