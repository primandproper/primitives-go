package redis

import (
	"context"

	"github.com/primandproper/primitives-go/v3/config"
	"github.com/primandproper/primitives-go/v3/internal/redisclient"

	validation "github.com/go-ozzo/ozzo-validation/v4"
)

// Config configures a Redis-backed consumer.
type Config struct {
	Username string        `env:"USERNAME" json:"username,omitempty" yaml:"username,omitempty"`
	Password config.Secret `env:"PASSWORD" json:"password,omitzero"  yaml:"password,omitempty"`
	// Namespace, when set, is transparently prepended to every key this cache
	// stores. It marks which entries the cache owns in a possibly shared
	// database, which is what makes Flush (and an empty-prefix
	// DeleteByPrefix) safe — and therefore possible. Include a trailing
	// delimiter if you want one (e.g. "myservice:"); the namespace is used
	// verbatim.
	Namespace string `env:"NAMESPACE" json:"namespace,omitempty" yaml:"namespace,omitempty"`
	// TLS encrypts the connection. It is off by default, in which case the
	// password and everything else travel in the clear.
	TLS       config.ClientTLS `envPrefix:"TLS_" json:"tls,omitzero"        yaml:"tls,omitempty"`
	Addresses []string         `env:"ADDRESSES"  json:"addresses,omitempty" yaml:"addresses,omitempty"`
	// DB is the index of the database to select. A cluster has only database 0,
	// so any other index is an error with one.
	DB      int  `env:"DB"      json:"db,omitempty"      yaml:"db,omitempty"`
	Cluster bool `env:"CLUSTER" json:"cluster,omitempty" yaml:"cluster,omitempty"`
}

// clusterMode reports whether the client should run in Redis Cluster mode. A
// cluster can be reached through a single seed address, so an explicit Cluster
// flag is honored in addition to the multi-address heuristic — otherwise a
// single-seed cluster is misclassified as single-node and multi-slot GetMany/
// SetMany fail with CROSSSLOT.
func (cfg *Config) clusterMode() bool {
	return cfg.Cluster || len(cfg.Addresses) > 1
}

var _ validation.ValidatableWithContext = (*Config)(nil)

// ValidateWithContext validates a Config struct.
func (cfg *Config) ValidateWithContext(ctx context.Context) error {
	return validation.ValidateStructWithContext(ctx, cfg,
		validation.Field(&cfg.Addresses, validation.Required, validation.Length(1, 0)),
		validation.Field(&cfg.TLS, validation.By(func(any) error { return cfg.TLS.ValidateWithContext(ctx) })),
		validation.Field(&cfg.DB, validation.By(func(any) error {
			return redisclient.ValidateDB(cfg.DB, cfg.Addresses, cfg.Cluster)
		})),
	)
}
