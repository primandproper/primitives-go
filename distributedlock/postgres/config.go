package postgres

import (
	"context"
	"time"

	"github.com/primandproper/primitives-go/v3/config"

	validation "github.com/go-ozzo/ozzo-validation/v4"
)

// DefaultConnWaitTimeout bounds how long Acquire waits to reserve a write-pool
// connection before giving up. See Config.ConnWaitTimeout.
const DefaultConnWaitTimeout = 5 * time.Second

// Config configures a Postgres-backed distributed locker. Namespace is mixed into
// the lock-id hash so independent services that share a Postgres cluster do not
// collide on the same advisory-lock id space.
type Config struct {
	// Namespace is mixed into the lock-id hash so independent services sharing a
	// Postgres cluster do not collide on the same advisory-lock id space.
	Namespace int32 `env:"NAMESPACE" json:"namespace,omitempty" yaml:"namespace,omitempty"`

	// ConnWaitTimeout bounds how long Acquire will wait to reserve a connection
	// from the write pool. Each held lock pins one write connection for its whole
	// lifetime, so a saturated pool would otherwise make Acquire block indefinitely
	// in database/sql's Conn(). When the wait is exceeded, Acquire returns
	// distributedlock.ErrLockNotAcquired instead of blocking. Zero uses
	// DefaultConnWaitTimeout; a negative value disables the bound (wait forever).
	ConnWaitTimeout config.Duration `env:"CONN_WAIT_TIMEOUT" json:"connWaitTimeout,omitempty" yaml:"connWaitTimeout,omitempty"`
}

var _ validation.ValidatableWithContext = (*Config)(nil)

// WithDefaults returns a copy of cfg with every unset field given its default.
// It never modifies cfg. A negative ConnWaitTimeout is a setting — no bound —
// and is kept.
func (cfg Config) WithDefaults() Config {
	if cfg.ConnWaitTimeout == 0 {
		cfg.ConnWaitTimeout = config.Duration(DefaultConnWaitTimeout)
	}

	return cfg
}

// ValidateWithContext validates cfg with its defaults applied. Namespace has no
// upper bound; any int32 is acceptable, and so is any ConnWaitTimeout, a
// negative one meaning no bound.
func (cfg *Config) ValidateWithContext(ctx context.Context) error {
	resolved := cfg.WithDefaults()

	return validation.ValidateStructWithContext(ctx, &resolved)
}
