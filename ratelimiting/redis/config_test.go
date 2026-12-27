package redis

import (
	"testing"

	"github.com/primandproper/primitives-go/v3/config"

	"github.com/shoenig/test"
)

func TestConfig_ValidateWithContext_Connection(T *testing.T) {
	T.Parallel()

	T.Run("accepts TLS and a database", func(t *testing.T) {
		t.Parallel()

		cfg := &Config{Name: "test", Addresses: []string{"localhost:6379"}}
		cfg.TLS, cfg.DB = config.ClientTLS{Enabled: true}, 2
		test.NoError(t, cfg.ValidateWithContext(t.Context()))
	})

	T.Run("refuses TLS settings without TLS", func(t *testing.T) {
		t.Parallel()

		cfg := &Config{Name: "test", Addresses: []string{"localhost:6379"}}
		cfg.TLS.CAFile = "ca.pem"
		test.ErrorContains(t, cfg.ValidateWithContext(t.Context()), "not enabled")
	})

	T.Run("refuses a database index with a cluster", func(t *testing.T) {
		t.Parallel()

		cfg := &Config{Name: "test", Addresses: []string{"localhost:6379"}}
		cfg.Cluster, cfg.DB = true, 2
		test.ErrorContains(t, cfg.ValidateWithContext(t.Context()), "cluster")
	})
}
