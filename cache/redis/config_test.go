package redis

import (
	"testing"

	"github.com/primandproper/primitives-go/v3/config"

	"github.com/shoenig/test"
)

func TestConfig_ValidateWithContext(T *testing.T) {
	T.Parallel()

	T.Run("standard", func(t *testing.T) {
		t.Parallel()

		ctx := t.Context()

		cfg := &Config{
			Addresses: []string{"localhost:6379"},
		}

		test.NoError(t, cfg.ValidateWithContext(ctx))
	})

	T.Run("with empty addresses", func(t *testing.T) {
		t.Parallel()

		ctx := t.Context()

		cfg := &Config{
			Addresses: []string{},
		}

		test.Error(t, cfg.ValidateWithContext(ctx))
	})

	T.Run("with nil addresses", func(t *testing.T) {
		t.Parallel()

		ctx := t.Context()

		cfg := &Config{}

		test.Error(t, cfg.ValidateWithContext(ctx))
	})
}

func TestConfig_clusterMode(T *testing.T) {
	T.Parallel()

	T.Run("single address is not cluster", func(t *testing.T) {
		t.Parallel()
		test.False(t, (&Config{Addresses: []string{"localhost:6379"}}).clusterMode())
	})

	T.Run("multiple addresses imply cluster", func(t *testing.T) {
		t.Parallel()
		test.True(t, (&Config{Addresses: []string{"a:6379", "b:6379"}}).clusterMode())
	})

	T.Run("single-seed cluster honored via explicit flag", func(t *testing.T) {
		t.Parallel()
		// Without the explicit flag this single-address config would be misclassified
		// as single-node and multi-slot ops would fail CROSSSLOT.
		test.True(t, (&Config{Addresses: []string{"seed:6379"}, Cluster: true}).clusterMode())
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
