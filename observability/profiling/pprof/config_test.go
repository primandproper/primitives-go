package pprof

import (
	"context"
	"testing"

	"github.com/shoenig/test"
)

func TestConfig_ValidateWithContext(T *testing.T) {
	T.Parallel()

	ctx := context.Background()

	T.Run("valid config", func(t *testing.T) {
		t.Parallel()
		c := &Config{Port: 6060}
		test.NoError(t, c.ValidateWithContext(ctx))
	})

	T.Run("defaults to loopback, and keeps an address that was set", func(t *testing.T) {
		t.Parallel()

		resolved := Config{}.WithDefaults()
		test.EqOp(t, "127.0.0.1", resolved.Address)
		test.EqOp(t, uint16(DefaultPort), resolved.Port)

		test.EqOp(t, "0.0.0.0", Config{Address: "0.0.0.0"}.WithDefaults().Address)
	})

	T.Run("default port is valid", func(t *testing.T) {
		t.Parallel()
		c := &Config{Port: DefaultPort}
		test.NoError(t, c.ValidateWithContext(ctx))
	})
}
