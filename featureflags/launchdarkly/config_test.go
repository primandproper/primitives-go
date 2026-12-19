package launchdarkly

import (
	"testing"
	"time"

	"github.com/shoenig/test"
)

func TestConfig_WithDefaults(T *testing.T) {
	T.Parallel()

	T.Run("defaults an unset init timeout", func(t *testing.T) {
		t.Parallel()

		test.EqOp(t, DefaultInitTimeout, Config{}.WithDefaults().InitTimeout)
	})

	T.Run("keeps a set init timeout", func(t *testing.T) {
		t.Parallel()

		test.EqOp(t, time.Minute, Config{InitTimeout: time.Minute}.WithDefaults().InitTimeout)
	})

	T.Run("leaves a negative init timeout for validation to refuse", func(t *testing.T) {
		t.Parallel()

		test.EqOp(t, -time.Second, Config{InitTimeout: -time.Second}.WithDefaults().InitTimeout)
	})

	T.Run("leaves the receiver alone", func(t *testing.T) {
		t.Parallel()

		cfg := Config{SDKKey: "sdk-key"}
		_ = cfg.WithDefaults()

		test.Eq(t, Config{SDKKey: "sdk-key"}, cfg)
	})
}

func TestConfig_ValidateWithContext(T *testing.T) {
	T.Parallel()

	T.Run("standard", func(t *testing.T) {
		t.Parallel()

		cfg := &Config{SDKKey: "sdk-key", InitTimeout: time.Second}

		test.NoError(t, cfg.ValidateWithContext(t.Context()))
	})

	T.Run("with an unset init timeout, which takes the default", func(t *testing.T) {
		t.Parallel()

		cfg := &Config{SDKKey: "sdk-key"}

		test.NoError(t, cfg.ValidateWithContext(t.Context()))
		test.Zero(t, cfg.InitTimeout, test.Sprint("validation wrote the default into the config"))
	})

	T.Run("with a missing SDK key", func(t *testing.T) {
		t.Parallel()

		test.Error(t, (&Config{}).ValidateWithContext(t.Context()))
	})

	T.Run("with a negative init timeout", func(t *testing.T) {
		t.Parallel()

		cfg := &Config{SDKKey: "sdk-key", InitTimeout: -time.Second}

		test.Error(t, cfg.ValidateWithContext(t.Context()))
	})
}
