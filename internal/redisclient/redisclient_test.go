package redisclient

import (
	"testing"

	"github.com/primandproper/primitives-go/v3/config"
	"github.com/primandproper/primitives-go/v3/errors"

	"github.com/redis/go-redis/v9"
	"github.com/shoenig/test"
	"github.com/shoenig/test/must"
)

func TestNew(T *testing.T) {
	T.Parallel()

	T.Run("a single address yields a single-node client", func(t *testing.T) {
		t.Parallel()

		c, err := New(Config{Addresses: []string{"localhost:6379"}})
		must.NoError(t, err)
		t.Cleanup(func() { _ = c.Close() })

		_, ok := c.(*redis.Client)
		test.True(t, ok)
	})

	T.Run("two or more addresses yield a cluster client", func(t *testing.T) {
		t.Parallel()

		c, err := New(Config{Addresses: []string{"localhost:6379", "localhost:6380"}})
		must.NoError(t, err)
		t.Cleanup(func() { _ = c.Close() })

		_, ok := c.(*redis.ClusterClient)
		test.True(t, ok)
	})

	T.Run("Cluster forces cluster mode for a single seed address", func(t *testing.T) {
		t.Parallel()

		// A cluster reached through one configuration endpoint. Misreading it as
		// single-node fails multi-key commands with CROSSSLOT.
		c, err := New(Config{Addresses: []string{"localhost:6379"}, Cluster: true})
		must.NoError(t, err)
		t.Cleanup(func() { _ = c.Close() })

		_, ok := c.(*redis.ClusterClient)
		test.True(t, ok)
	})

	T.Run("no addresses is an error, not a nil client", func(t *testing.T) {
		t.Parallel()

		c, err := New(Config{})
		test.ErrorIs(t, err, errors.ErrEmptyInputParameter)
		test.Nil(t, c)
	})

	T.Run("carries the shared timeouts", func(t *testing.T) {
		t.Parallel()

		c, err := New(Config{Addresses: []string{"localhost:6379"}, Username: "u", Password: "p"})
		must.NoError(t, err)
		t.Cleanup(func() { _ = c.Close() })

		single, ok := c.(*redis.Client)
		must.True(t, ok)

		// Without these a Redis that has stopped answering is an unbounded stall
		// rather than an error the caller can act on.
		opts := single.Options()
		test.EqOp(t, defaultTimeout, opts.DialTimeout)
		test.EqOp(t, defaultTimeout, opts.ReadTimeout)
		test.EqOp(t, defaultTimeout, opts.WriteTimeout)
		test.EqOp(t, "u", opts.Username)
		test.EqOp(t, "p", opts.Password)
	})

	T.Run("carries the TLS settings to either kind of client", func(t *testing.T) {
		t.Parallel()

		cfg := Config{Addresses: []string{"localhost:6379"}, TLS: config.ClientTLS{Enabled: true, ServerName: "redis.example"}, DB: 3}

		c, err := New(cfg)
		must.NoError(t, err)
		t.Cleanup(func() { _ = c.Close() })

		single, ok := c.(*redis.Client)
		must.True(t, ok)
		must.NotNil(t, single.Options().TLSConfig)
		test.EqOp(t, "redis.example", single.Options().TLSConfig.ServerName)
		test.EqOp(t, 3, single.Options().DB)

		cfg.Cluster, cfg.DB = true, 0

		c, err = New(cfg)
		must.NoError(t, err)
		t.Cleanup(func() { _ = c.Close() })

		cluster, ok := c.(*redis.ClusterClient)
		must.True(t, ok)
		must.NotNil(t, cluster.Options().TLSConfig)
	})

	T.Run("does not share the caller's address list", func(t *testing.T) {
		t.Parallel()

		addresses := []string{"localhost:6379"}

		c, err := New(Config{Addresses: addresses, Cluster: true})
		must.NoError(t, err)
		t.Cleanup(func() { _ = c.Close() })

		cluster, ok := c.(*redis.ClusterClient)
		must.True(t, ok)

		addresses[0] = "changed"
		test.Eq(t, []string{"localhost:6379"}, cluster.Options().Addrs)
	})

	T.Run("TLS settings that cannot be used are an error, not a plaintext client", func(t *testing.T) {
		t.Parallel()

		c, err := New(Config{Addresses: []string{"localhost:6379"}, TLS: config.ClientTLS{ServerName: "x"}})
		test.Error(t, err)
		test.Nil(t, c)
	})

	T.Run("a database a cluster does not have is an error", func(t *testing.T) {
		t.Parallel()

		_, err := New(Config{Addresses: []string{"localhost:6379"}, Cluster: true, DB: 1})
		test.Error(t, err)
	})
}

func TestValidateDB(t *testing.T) {
	t.Parallel()

	one, two := []string{"a:6379"}, []string{"a:6379", "b:6379"}

	test.NoError(t, ValidateDB(0, one, false))
	test.NoError(t, ValidateDB(5, one, false))
	test.NoError(t, ValidateDB(0, two, true))
	test.Error(t, ValidateDB(-1, one, false))
	test.Error(t, ValidateDB(1, one, true))
	test.Error(t, ValidateDB(1, two, false))
}
