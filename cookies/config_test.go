package cookies

import (
	"testing"
	"time"

	"github.com/primandproper/primitives-go/v3/config"

	"github.com/shoenig/test"
	"github.com/shoenig/test/must"
)

func TestConfig_ValidateWithContext(T *testing.T) {
	T.Parallel()

	T.Run("standard", func(t *testing.T) {
		t.Parallel()

		cfg := &Config{
			Lifetime: config.Duration(24 * time.Hour),
		}

		test.NoError(t, cfg.ValidateWithContext(t.Context()))
	})

	T.Run("with lifetime below minimum", func(t *testing.T) {
		t.Parallel()

		cfg := &Config{
			Lifetime: config.Duration(1 * time.Minute),
		}

		test.Error(t, cfg.ValidateWithContext(t.Context()))
	})

	T.Run("with no lifetime", func(t *testing.T) {
		t.Parallel()

		cfg := &Config{Domain: "example.com"}

		err := cfg.ValidateWithContext(t.Context())
		must.Error(t, err)
		test.StrContains(t, err.Error(), "lifetime")
	})

	T.Run("with explicit SameSite policy", func(t *testing.T) {
		t.Parallel()

		cfg := &Config{
			Lifetime: config.Duration(24 * time.Hour),
			SameSite: SameSiteStrict,
		}

		test.NoError(t, cfg.ValidateWithContext(t.Context()))
	})

	T.Run("with unsupported SameSite value", func(t *testing.T) {
		t.Parallel()

		cfg := &Config{
			Lifetime: config.Duration(24 * time.Hour),
			SameSite: "sideways",
		}

		test.Error(t, cfg.ValidateWithContext(t.Context()))
	})

	T.Run("with SameSite=None but not SecureOnly", func(t *testing.T) {
		t.Parallel()

		cfg := &Config{
			Lifetime: config.Duration(24 * time.Hour),
			SameSite: SameSiteNone,
		}

		test.Error(t, cfg.ValidateWithContext(t.Context()))
	})

	T.Run("with SameSite=None and SecureOnly", func(t *testing.T) {
		t.Parallel()

		cfg := &Config{
			Lifetime:   config.Duration(24 * time.Hour),
			SameSite:   SameSiteNone,
			SecureOnly: true,
		}

		test.NoError(t, cfg.ValidateWithContext(t.Context()))
	})
}
