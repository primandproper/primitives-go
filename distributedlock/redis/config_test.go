package redis

import (
	"testing"

	"github.com/primandproper/primitives-go/v3/config"
	platformerrors "github.com/primandproper/primitives-go/v3/errors"

	"github.com/shoenig/test"
	"github.com/shoenig/test/must"
)

func TestConfig_ValidateWithContext(T *testing.T) {
	T.Parallel()

	T.Run("nil config", func(t *testing.T) {
		t.Parallel()
		var cfg *Config
		must.ErrorIs(t, cfg.ValidateWithContext(t.Context()), platformerrors.ErrNilInputParameter)
	})

	T.Run("missing addresses", func(t *testing.T) {
		t.Parallel()
		cfg := &Config{}
		err := cfg.ValidateWithContext(t.Context())
		must.Error(t, err)
		test.StrContains(t, err.Error(), "addresses")
	})

	T.Run("happy path", func(t *testing.T) {
		t.Parallel()
		cfg := &Config{Addresses: []string{"localhost:6379"}}
		must.NoError(t, cfg.ValidateWithContext(t.Context()))
	})
}

func TestConfig_WithDefaults(T *testing.T) {
	T.Parallel()

	T.Run("fills in the key prefix", func(t *testing.T) {
		t.Parallel()

		test.EqOp(t, DefaultKeyPrefix, Config{}.WithDefaults().KeyPrefix)
	})

	T.Run("keeps a set key prefix", func(t *testing.T) {
		t.Parallel()

		test.EqOp(t, "mine:", Config{KeyPrefix: "mine:"}.WithDefaults().KeyPrefix)
	})

	T.Run("leaves the receiver alone", func(t *testing.T) {
		t.Parallel()

		cfg := Config{}
		_ = cfg.WithDefaults()

		test.Eq(t, Config{}, cfg)
	})
}

func TestConfig_ValidateWithContext_Connection(T *testing.T) {
	T.Parallel()

	T.Run("accepts TLS and a database", func(t *testing.T) {
		t.Parallel()

		cfg := &Config{Addresses: []string{"localhost:6379"}}
		cfg.TLS, cfg.DB = config.ClientTLS{Enabled: true}, 2
		test.NoError(t, cfg.ValidateWithContext(t.Context()))
	})

	T.Run("refuses TLS settings without TLS", func(t *testing.T) {
		t.Parallel()

		cfg := &Config{Addresses: []string{"localhost:6379"}}
		cfg.TLS.CAFile = "ca.pem"
		test.ErrorContains(t, cfg.ValidateWithContext(t.Context()), "not enabled")
	})

	T.Run("refuses a database index with a cluster", func(t *testing.T) {
		t.Parallel()

		cfg := &Config{Addresses: []string{"localhost:6379"}}
		cfg.Cluster, cfg.DB = true, 2
		test.ErrorContains(t, cfg.ValidateWithContext(t.Context()), "cluster")
	})
}
