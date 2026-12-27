package sqs

import (
	"context"
	"time"

	"github.com/primandproper/primitives-go/v3/config"
	"github.com/primandproper/primitives-go/v3/errors"

	validation "github.com/go-ozzo/ozzo-validation/v4"
)

const (
	// DefaultMaxMessages is how many messages a consumer asks for at a time
	// unless Config.MaxMessages says otherwise. It is the most SQS allows.
	DefaultMaxMessages = maxBatchSize

	// maxBatchSize is the most messages SQS takes or gives in one request.
	maxBatchSize = 10

	// maxVisibilityTimeout is the longest SQS will hide a message for.
	maxVisibilityTimeout = 12 * time.Hour
)

// Config configures an SQS-backed publisher or consumer. A publisher reads only
// QueueAddress.
type Config struct {
	// QueueAddress overrides the AWS endpoint the SDK would otherwise resolve,
	// which is what points this at localstack. Leaving it empty is the ordinary
	// case: credentials and region come from the ambient AWS configuration.
	QueueAddress string `env:"QUEUE_ADDRESS" json:"queueAddress,omitempty" yaml:"queueAddress,omitempty"`

	// MaxMessages is the most messages one receive may return, from 1 to 10.
	// Zero means DefaultMaxMessages.
	MaxMessages int `env:"MAX_MESSAGES" json:"maxMessages,omitempty" yaml:"maxMessages,omitempty"`

	// VisibilityTimeout is how long a received message stays hidden from other
	// consumers, and so how long one whose handler failed waits to come back. It
	// is a whole number of seconds, up to 12 hours. Zero leaves it to the queue's
	// own setting.
	VisibilityTimeout config.Duration `env:"VISIBILITY_TIMEOUT" json:"visibilityTimeout,omitempty" yaml:"visibilityTimeout,omitempty"`

	// DisableHeartbeat stops a consumer from extending the visibility timeout of
	// the messages it holds. The timeout then has to cover the handling of
	// everything one receive returned.
	DisableHeartbeat bool `env:"DISABLE_HEARTBEAT" json:"disableHeartbeat,omitempty" yaml:"disableHeartbeat,omitempty"`
}

var _ validation.ValidatableWithContext = (*Config)(nil)

// WithDefaults returns a copy of cfg with an unset MaxMessages given its default.
// It never modifies cfg. VisibilityTimeout has no default here, because the queue
// has one.
func (cfg Config) WithDefaults() Config {
	if cfg.MaxMessages == 0 {
		cfg.MaxMessages = DefaultMaxMessages
	}

	return cfg
}

// ValidateWithContext validates cfg with its defaults applied. The zero Config is
// valid: it is a deployment using the real AWS endpoint and the queue's own
// visibility timeout.
func (cfg *Config) ValidateWithContext(ctx context.Context) error {
	resolved := cfg.WithDefaults()

	return validation.ValidateStructWithContext(ctx, &resolved,
		validation.Field(&resolved.MaxMessages, validation.Min(1), validation.Max(maxBatchSize)),
		validation.Field(&resolved.VisibilityTimeout, validation.By(func(any) error {
			timeout := resolved.VisibilityTimeout.Duration()
			if timeout < 0 || timeout > maxVisibilityTimeout || timeout%time.Second != 0 {
				return errors.Newf("must be a whole number of seconds from 0s to %s, got %s", maxVisibilityTimeout, timeout)
			}

			return nil
		})),
	)
}
