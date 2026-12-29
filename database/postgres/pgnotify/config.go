package pgnotify

import (
	"context"
	"time"

	"github.com/primandproper/primitives-go/v3/config"

	validation "github.com/go-ozzo/ozzo-validation/v4"
)

const (
	// MaxChannelLength bounds a channel name. It is Postgres' NAMEDATALEN - 1:
	// the server truncates anything longer, and a truncated name is a name that
	// may no longer be the one the producer is notifying.
	MaxChannelLength = 63

	// DefaultMinReconnectBackoff is how long the listener waits before its first
	// reconnect attempt.
	DefaultMinReconnectBackoff = 100 * time.Millisecond

	// DefaultMaxReconnectBackoff caps the reconnect delay. It is deliberately
	// short for a backoff ceiling: while the listener is away the consumer is
	// running on its poll interval alone, so this bounds how long a cluster
	// failover degrades latency rather than how long a doomed connection is
	// retried.
	DefaultMaxReconnectBackoff = 30 * time.Second
)

// Config configures a Listener.
//
// There is no pool here, and no database.Client. LISTEN pins a session for the
// lifetime of the process, and postgres.PgxAccess's pools cap the union of the
// native and database/sql surfaces — so a listener that borrowed a connection
// would permanently cost the application one pool slot. It dials its own.
type Config struct {
	// ConnectionString is the DSN the listener dials. It must reach the primary:
	// NOTIFY does not cross replication, so a replica connects, listens, and
	// hears nothing forever.
	//
	// It must also not pass through a pooler in transaction or statement
	// pooling mode, which breaks LISTEN outright. See the package
	// documentation.
	ConnectionString config.Secret `env:"CONNECTION_STRING" json:"connectionString,omitzero" yaml:"connectionString,omitempty"`

	// Channel is the NOTIFY channel to listen on. It is validated as a SQL
	// identifier because LISTEN is a utility statement and cannot bind
	// parameters — the name is rendered into the statement, quoted, rather than
	// bound.
	//
	// It must match the name the producer notifies byte for byte; prefer
	// lowercase.
	Channel string `env:"CHANNEL" json:"channel,omitempty" yaml:"channel,omitempty"`

	// MinReconnectBackoff is the delay before the first reconnect attempt,
	// doubling up to MaxReconnectBackoff and resetting once a session is
	// established.
	MinReconnectBackoff config.Duration `env:"MIN_RECONNECT_BACKOFF" json:"minReconnectBackoff,omitempty" yaml:"minReconnectBackoff,omitempty"`

	// MaxReconnectBackoff caps the reconnect delay. It must be no less than
	// MinReconnectBackoff, defaulted or set: a ceiling below the floor would make
	// the backoff shrink as it escalated, and is a validation error rather than
	// a ceiling quietly raised. That includes a MinReconnectBackoff set above
	// DefaultMaxReconnectBackoff with this left unset — set both.
	MaxReconnectBackoff config.Duration `env:"MAX_RECONNECT_BACKOFF" json:"maxReconnectBackoff,omitempty" yaml:"maxReconnectBackoff,omitempty"`
}

var _ validation.ValidatableWithContext = (*Config)(nil)

// WithDefaults returns a copy of cfg with every unset knob given the package
// default. It never modifies cfg. Only an unset (zero) knob is defaulted; a
// negative one is left for ValidateWithContext to refuse.
func (cfg Config) WithDefaults() Config {
	if cfg.MinReconnectBackoff == 0 {
		cfg.MinReconnectBackoff = config.Duration(DefaultMinReconnectBackoff)
	}

	if cfg.MaxReconnectBackoff == 0 {
		cfg.MaxReconnectBackoff = config.Duration(DefaultMaxReconnectBackoff)
	}

	return cfg
}

// ValidateWithContext validates cfg with its defaults applied.
func (cfg *Config) ValidateWithContext(ctx context.Context) error {
	resolved := cfg.WithDefaults()

	return validation.ValidateStructWithContext(ctx, &resolved,
		validation.Field(&resolved.ConnectionString, validation.Required),
		validation.Field(&resolved.Channel, validation.Required, validation.Length(1, MaxChannelLength)),
		validation.Field(&resolved.MinReconnectBackoff, validation.Min(time.Millisecond)),
		validation.Field(&resolved.MaxReconnectBackoff, validation.Min(resolved.MinReconnectBackoff)),
	)
}
