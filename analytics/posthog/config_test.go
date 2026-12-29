package posthog

import (
	"testing"

	"github.com/primandproper/primitives-go/v3/config"

	"github.com/shoenig/test/must"
)

func TestConfig_ValidateWithContext(T *testing.T) {
	T.Parallel()

	T.Run("standard", func(t *testing.T) {
		t.Parallel()

		cfg := &Config{APIKey: config.Secret(t.Name())}

		must.NoError(t, cfg.ValidateWithContext(t.Context()))
	})

	T.Run("with empty API key", func(t *testing.T) {
		t.Parallel()

		cfg := &Config{}

		must.Error(t, cfg.ValidateWithContext(t.Context()))
	})
}
