package redis

import (
	"context"

	"github.com/primandproper/primitives-go/v3/config"
	"github.com/primandproper/primitives-go/v3/internal/redisclient"

	validation "github.com/go-ozzo/ozzo-validation/v4"
)

// Config configures a Redis-backed consumer.
type Config struct {
	Username       string        `env:"USERNAME"        json:"username,omitempty"       yaml:"username,omitempty"`
	Password       config.Secret `env:"PASSWORD"        json:"password,omitzero"        yaml:"password,omitempty"`
	QueueAddresses []string      `env:"QUEUE_ADDRESSES" json:"queueAddresses,omitempty" yaml:"queueAddresses,omitempty"`
	// TLS encrypts the connection. It is off by default, in which case the
	// password and everything else travel in the clear.
	TLS config.ClientTLS `envPrefix:"TLS_" json:"tls,omitzero" yaml:"tls,omitempty"`
	// Cluster declares that QueueAddresses reaches a Redis Cluster. Two or more
	// addresses already imply one; set it when a cluster is reached through a
	// single address.
	Cluster bool `env:"CLUSTER" json:"cluster,omitempty" yaml:"cluster,omitempty"`
	// DB is the index of the database to select. A cluster has only database 0,
	// so any other index is an error with one. Pub/sub ignores the database, so
	// this does not keep two deployments' topics apart.
	DB int `env:"DB" json:"db,omitempty" yaml:"db,omitempty"`
}

var _ validation.ValidatableWithContext = (*Config)(nil)

// ValidateWithContext validates a Config struct.
func (cfg *Config) ValidateWithContext(ctx context.Context) error {
	return validation.ValidateStructWithContext(ctx, cfg,
		validation.Field(&cfg.QueueAddresses, validation.Required),
		validation.Field(&cfg.TLS, validation.By(func(any) error { return cfg.TLS.ValidateWithContext(ctx) })),
		validation.Field(&cfg.DB, validation.By(func(any) error {
			return redisclient.ValidateDB(cfg.DB, cfg.QueueAddresses, cfg.Cluster)
		})),
	)
}
