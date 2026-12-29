package retrycfg

import (
	"context"
	"testing"
	"time"

	"github.com/primandproper/primitives-go/v3/config"

	"github.com/shoenig/test"
	"github.com/shoenig/test/must"
)

func TestConfig_WithDefaults(T *testing.T) {
	T.Parallel()

	T.Run("sets defaults for zero values", func(t *testing.T) {
		t.Parallel()

		cfg := Config{}.WithDefaults()

		test.EqOp(t, uint(3), cfg.MaxAttempts)
		test.EqOp(t, 100*time.Millisecond, cfg.InitialDelay.Duration())
		test.EqOp(t, 5*time.Second, cfg.MaxDelay.Duration())
		test.EqOp(t, 2.0, cfg.Multiplier)
		test.EqOp(t, JitterEqual, cfg.Jitter)
	})

	T.Run("preserves non-zero values", func(t *testing.T) {
		t.Parallel()

		cfg := Config{
			MaxAttempts:  7,
			InitialDelay: config.Duration(1 * time.Second),
			MaxDelay:     config.Duration(10 * time.Second),
			Multiplier:   3.0,
			Jitter:       JitterNone,
		}.WithDefaults()

		test.EqOp(t, uint(7), cfg.MaxAttempts)
		test.EqOp(t, 1*time.Second, cfg.InitialDelay.Duration())
		test.EqOp(t, 10*time.Second, cfg.MaxDelay.Duration())
		test.EqOp(t, 3.0, cfg.Multiplier)
		test.EqOp(t, JitterNone, cfg.Jitter)
	})

	T.Run("leaves invalid values for validation to refuse", func(t *testing.T) {
		t.Parallel()

		invalid := Config{
			MaxAttempts:  2,
			InitialDelay: config.Duration(-1 * time.Second),
			MaxDelay:     config.Duration(-1 * time.Second),
			Multiplier:   0.5,
			Jitter:       "fulll",
		}

		test.EqOp(t, invalid, invalid.WithDefaults())
	})

	T.Run("leaves the receiver alone", func(t *testing.T) {
		t.Parallel()

		cfg := Config{}
		_ = cfg.WithDefaults()

		test.EqOp(t, Config{}, cfg)
	})
}

func TestConfig_ValidateWithContext(T *testing.T) {
	T.Parallel()

	T.Run("valid config", func(t *testing.T) {
		t.Parallel()

		ctx := context.Background()
		cfg := &Config{
			MaxAttempts:  1,
			InitialDelay: config.Duration(time.Millisecond),
			MaxDelay:     config.Duration(time.Second),
			Multiplier:   2.0,
		}

		err := cfg.ValidateWithContext(ctx)
		must.NoError(t, err)
	})

	T.Run("zero value", func(t *testing.T) {
		t.Parallel()

		// The package documents the zero value as meaningful; validating before
		// defaulting used to reject it on three blank fields.
		must.NoError(t, (&Config{}).ValidateWithContext(t.Context()))
	})

	T.Run("negative InitialDelay", func(t *testing.T) {
		t.Parallel()

		ctx := context.Background()
		cfg := &Config{
			MaxAttempts:  1,
			InitialDelay: config.Duration(-time.Millisecond),
			MaxDelay:     config.Duration(time.Second),
			Multiplier:   2.0,
		}

		err := cfg.ValidateWithContext(ctx)
		must.Error(t, err)
	})

	T.Run("negative MaxDelay", func(t *testing.T) {
		t.Parallel()

		cfg := &Config{MaxDelay: config.Duration(-time.Second)}

		must.Error(t, cfg.ValidateWithContext(t.Context()))
	})

	T.Run("every named jitter is valid and a misspelled one is not", func(t *testing.T) {
		t.Parallel()

		for _, jitter := range []string{JitterEqual, JitterFull, JitterNone} {
			must.NoError(t, (&Config{Jitter: jitter}).ValidateWithContext(t.Context()))
		}

		must.Error(t, (&Config{Jitter: "nome"}).ValidateWithContext(t.Context()))
	})

	T.Run("invalid Multiplier", func(t *testing.T) {
		t.Parallel()

		ctx := context.Background()
		cfg := &Config{
			MaxAttempts:  1,
			InitialDelay: config.Duration(time.Millisecond),
			MaxDelay:     config.Duration(time.Second),
			Multiplier:   0.5,
		}

		err := cfg.ValidateWithContext(ctx)
		must.Error(t, err)
	})
}
