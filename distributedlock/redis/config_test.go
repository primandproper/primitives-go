package redis

import (
	"testing"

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
