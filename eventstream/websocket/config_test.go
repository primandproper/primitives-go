package websocket

import (
	"testing"
	"time"

	"github.com/primandproper/primitives-go/v3/config"
	"github.com/primandproper/primitives-go/v3/pointer"

	"github.com/shoenig/test"
	"github.com/shoenig/test/must"
)

func TestConfig_WithDefaults(T *testing.T) {
	T.Parallel()

	T.Run("fills what is unset", func(t *testing.T) {
		t.Parallel()

		resolved := Config{}.WithDefaults()

		must.NotNil(t, resolved.HeartbeatInterval)
		test.EqOp(t, DefaultHeartbeatInterval, resolved.HeartbeatInterval.Duration())
		test.EqOp(t, DefaultBufferSize, resolved.ReadBufferSize)
		test.EqOp(t, DefaultBufferSize, resolved.WriteBufferSize)
	})

	T.Run("keeps an explicit zero heartbeat", func(t *testing.T) {
		t.Parallel()

		resolved := Config{HeartbeatInterval: pointer.To(config.Duration(0))}.WithDefaults()

		must.NotNil(t, resolved.HeartbeatInterval)
		test.EqOp(t, 0, *resolved.HeartbeatInterval)
	})
}

func TestConfig_ValidateWithContext(T *testing.T) {
	T.Parallel()

	T.Run("standard", func(t *testing.T) {
		t.Parallel()

		test.NoError(t, (&Config{}).ValidateWithContext(t.Context()))
	})

	T.Run("a zero heartbeat is valid", func(t *testing.T) {
		t.Parallel()

		cfg := &Config{HeartbeatInterval: pointer.To(config.Duration(0))}
		test.NoError(t, cfg.ValidateWithContext(t.Context()))
	})

	for name, cfg := range map[string]*Config{
		"heartbeat":         {HeartbeatInterval: pointer.To(config.Duration(-time.Second))},
		"max message bytes": {MaxMessageBytes: -1},
		"read buffer":       {ReadBufferSize: -1},
		"write buffer":      {WriteBufferSize: -1},
	} {
		T.Run("refuses a negative "+name, func(t *testing.T) {
			t.Parallel()

			test.Error(t, cfg.ValidateWithContext(t.Context()))
		})
	}
}
