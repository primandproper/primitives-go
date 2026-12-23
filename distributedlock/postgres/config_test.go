package postgres

import (
	"testing"
	"time"

	"github.com/primandproper/primitives-go/v3/config"

	"github.com/shoenig/test"
	"github.com/shoenig/test/must"
)

func TestConfig_ValidateWithContext(T *testing.T) {
	T.Parallel()

	T.Run("happy path zero namespace", func(t *testing.T) {
		t.Parallel()
		cfg := &Config{}
		must.NoError(t, cfg.ValidateWithContext(t.Context()))
	})

	T.Run("happy path explicit namespace", func(t *testing.T) {
		t.Parallel()
		cfg := &Config{Namespace: 42}
		must.NoError(t, cfg.ValidateWithContext(t.Context()))
	})
}

func TestConfig_WithDefaults(T *testing.T) {
	T.Parallel()

	T.Run("fills in the connection wait timeout", func(t *testing.T) {
		t.Parallel()

		test.EqOp(t, DefaultConnWaitTimeout, Config{}.WithDefaults().ConnWaitTimeout.Duration())
	})

	T.Run("keeps a negative timeout, which means no bound", func(t *testing.T) {
		t.Parallel()

		test.EqOp(t, -time.Second, Config{ConnWaitTimeout: config.Duration(-time.Second)}.WithDefaults().ConnWaitTimeout.Duration())
	})

	T.Run("leaves the receiver alone", func(t *testing.T) {
		t.Parallel()

		cfg := Config{}
		_ = cfg.WithDefaults()

		test.EqOp(t, Config{}, cfg)
	})
}
