package websocket

import (
	"context"

	"github.com/primandproper/primitives-go/v3/config"
	eswebsocket "github.com/primandproper/primitives-go/v3/eventstream/websocket"

	validation "github.com/go-ozzo/ozzo-validation/v4"
)

// Config holds WebSocket async notifier configuration.
type Config struct {
	// HeartbeatInterval is how often each client is pinged. Unset, it is
	// eventstream/websocket's DefaultHeartbeatInterval; set to zero, there is no
	// heartbeat, and a client that vanishes is only noticed when writing to it fails.
	HeartbeatInterval *config.Duration `env:"HEARTBEAT_INTERVAL" json:"heartbeatInterval,omitempty" yaml:"heartbeatInterval,omitempty"`
	// AllowedOrigins is the set of exact Origin header values permitted to connect,
	// such as "https://app.example.com". When empty, only same-origin requests are
	// permitted. A non-empty list replaces that rule, so it has to name this
	// service's own origin too if pages served from it connect.
	AllowedOrigins []string `env:"ALLOWED_ORIGINS" json:"allowedOrigins,omitempty" yaml:"allowedOrigins,omitempty"`
	// MaxMessageBytes is the largest message a client may send. Whatever a client
	// sends is discarded, but a larger message closes its connection. Unset, it is
	// eventstream/websocket's DefaultSendOnlyMaxMessageBytes, 4 KiB. There is no way
	// to ask for no limit.
	MaxMessageBytes int64 `env:"MAX_MESSAGE_BYTES" json:"maxMessageBytes,omitempty" yaml:"maxMessageBytes,omitempty"`
	ReadBufferSize  int   `env:"READ_BUFFER_SIZE"  json:"readBufferSize,omitempty"  yaml:"readBufferSize,omitempty"`
	WriteBufferSize int   `env:"WRITE_BUFFER_SIZE" json:"writeBufferSize,omitempty" yaml:"writeBufferSize,omitempty"`
}

var _ validation.ValidatableWithContext = (*Config)(nil)

// ValidateWithContext validates a Config struct, by the rules of the event stream
// config it becomes.
func (cfg *Config) ValidateWithContext(ctx context.Context) error {
	return cfg.eventStreamConfig().ValidateWithContext(ctx)
}

// eventStreamConfig is the config for the upgrader behind the notifier, which is
// where the defaults and the rules for these settings live.
func (cfg *Config) eventStreamConfig() *eswebsocket.Config {
	return &eswebsocket.Config{
		AllowedOrigins:    cfg.AllowedOrigins,
		HeartbeatInterval: cfg.HeartbeatInterval,
		MaxMessageBytes:   cfg.MaxMessageBytes,
		ReadBufferSize:    cfg.ReadBufferSize,
		WriteBufferSize:   cfg.WriteBufferSize,
	}
}
