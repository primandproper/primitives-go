package pyroscope

import (
	"context"
	"testing"
	"time"

	"github.com/primandproper/primitives-go/v3/internal/duration"

	"github.com/shoenig/test"
)

func TestConfig_ValidateWithContext(T *testing.T) {
	T.Parallel()

	ctx := context.Background()

	T.Run("valid config", func(t *testing.T) {
		t.Parallel()
		c := &Config{
			ServerAddress: "http://localhost:4040",
			UploadRate:    duration.Duration(15 * time.Second),
		}
		test.NoError(t, c.ValidateWithContext(ctx))
	})

	T.Run("missing server address", func(t *testing.T) {
		t.Parallel()
		c := &Config{
			UploadRate: duration.Duration(15 * time.Second),
		}
		test.Error(t, c.ValidateWithContext(ctx))
	})

	T.Run("missing upload rate takes the default", func(t *testing.T) {
		t.Parallel()
		c := &Config{
			ServerAddress: "http://localhost:4040",
		}
		test.NoError(t, c.ValidateWithContext(ctx))
		test.EqOp(t, DefaultUploadRate, c.WithDefaults().UploadRate.Duration())
		test.EqOp(t, time.Duration(0), c.UploadRate.Duration())
	})

	T.Run("negative upload rate", func(t *testing.T) {
		t.Parallel()
		c := &Config{
			ServerAddress: "http://localhost:4040",
			UploadRate:    duration.Duration(-time.Second),
		}
		test.Error(t, c.ValidateWithContext(ctx))
	})
}
