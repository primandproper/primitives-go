package websocket

import (
	"context"
	"time"

	"github.com/primandproper/primitives-go/v3/config"
	"github.com/primandproper/primitives-go/v3/errors"
	"github.com/primandproper/primitives-go/v3/pointer"

	validation "github.com/go-ozzo/ozzo-validation/v4"
)

const (
	// DefaultHeartbeatInterval is the HeartbeatInterval of a config that leaves it
	// unset.
	DefaultHeartbeatInterval = 30 * time.Second
	// DefaultBufferSize is the ReadBufferSize and WriteBufferSize of a config that
	// leaves them unset.
	DefaultBufferSize = 1024
	// DefaultSendOnlyMaxMessageBytes is the read limit of a send-only stream when
	// MaxMessageBytes is unset. Whatever such a client sends is discarded.
	DefaultSendOnlyMaxMessageBytes int64 = 4 << 10
	// DefaultBidirectionalMaxMessageBytes is the read limit of a bidirectional stream
	// when MaxMessageBytes is unset.
	DefaultBidirectionalMaxMessageBytes int64 = 64 << 10
)

// Config holds WebSocket-specific configuration.
type Config struct {
	// HeartbeatInterval is how often the client is pinged. Unset, it is
	// DefaultHeartbeatInterval; set to zero, there is no heartbeat. It is a pointer
	// so that the two can be told apart.
	HeartbeatInterval *config.Duration `env:"HEARTBEAT_INTERVAL" json:"heartbeatInterval,omitempty" yaml:"heartbeatInterval,omitempty"`
	// AllowedOrigins is the set of exact Origin header values permitted to upgrade.
	// When empty, upgrades are restricted to same-origin requests.
	AllowedOrigins []string `env:"ALLOWED_ORIGINS" json:"allowedOrigins,omitempty" yaml:"allowedOrigins,omitempty"`
	// MaxMessageBytes is the largest message a client may send. A larger one closes
	// the connection without being read. Unset, the limit depends on the kind of
	// stream: DefaultSendOnlyMaxMessageBytes or DefaultBidirectionalMaxMessageBytes.
	// There is no way to ask for no limit.
	MaxMessageBytes int64 `env:"MAX_MESSAGE_BYTES" json:"maxMessageBytes,omitempty" yaml:"maxMessageBytes,omitempty"`
	ReadBufferSize  int   `env:"READ_BUFFER_SIZE"  json:"readBufferSize,omitempty"  yaml:"readBufferSize,omitempty"`
	WriteBufferSize int   `env:"WRITE_BUFFER_SIZE" json:"writeBufferSize,omitempty" yaml:"writeBufferSize,omitempty"`
}

var _ validation.ValidatableWithContext = (*Config)(nil)

// WithDefaults returns a copy of cfg with every unset field given its default. It
// never modifies cfg.
//
// MaxMessageBytes is left unset, because one config builds both kinds of stream and
// their defaults differ. The upgrade picks between them.
func (cfg Config) WithDefaults() Config {
	if cfg.HeartbeatInterval == nil {
		cfg.HeartbeatInterval = pointer.To(config.Duration(DefaultHeartbeatInterval))
	}

	if cfg.ReadBufferSize == 0 {
		cfg.ReadBufferSize = DefaultBufferSize
	}

	if cfg.WriteBufferSize == 0 {
		cfg.WriteBufferSize = DefaultBufferSize
	}

	return cfg
}

// ValidateWithContext validates cfg with its defaults applied.
func (cfg *Config) ValidateWithContext(ctx context.Context) error {
	resolved := cfg.WithDefaults()

	return validation.ValidateStructWithContext(ctx, &resolved,
		validation.Field(&resolved.HeartbeatInterval, validation.By(func(any) error {
			if *resolved.HeartbeatInterval < 0 {
				return errors.New("must be a non-negative duration; zero disables the heartbeat")
			}

			return nil
		})),
		validation.Field(&resolved.MaxMessageBytes, validation.Min(int64(0))),
		validation.Field(&resolved.ReadBufferSize, validation.Min(0)),
		validation.Field(&resolved.WriteBufferSize, validation.Min(0)),
	)
}
