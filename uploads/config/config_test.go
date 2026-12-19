package uploadscfg

import (
	"testing"

	"github.com/primandproper/primitives-go/v3/uploads/objectstorage"

	"github.com/shoenig/test"
)

func TestConfig_ValidateWithContext(T *testing.T) {
	T.Parallel()

	T.Run("standard", func(t *testing.T) {
		t.Parallel()

		ctx := t.Context()
		cfg := &Config{
			Storage: objectstorage.Config{
				FilesystemConfig: &objectstorage.FilesystemConfig{RootDirectory: "/blah"},
				BucketName:       "blahs",
				Provider:         objectstorage.FilesystemProvider,
			},
			Debug: false,
		}

		test.NoError(t, cfg.ValidateWithContext(ctx))
	})

	T.Run("with empty storage", func(t *testing.T) {
		t.Parallel()

		ctx := t.Context()
		cfg := &Config{}

		test.Error(t, cfg.ValidateWithContext(ctx))
	})

	T.Run("with invalid storage", func(t *testing.T) {
		t.Parallel()

		// Storage is a struct value that validates on its pointer, which a bare
		// validation.Field would skip: an unknown provider has to be reported.
		ctx := t.Context()
		cfg := &Config{
			Storage: objectstorage.Config{
				FilesystemConfig: &objectstorage.FilesystemConfig{RootDirectory: "/blah"},
				BucketName:       "blahs",
				Provider:         "blahs",
			},
		}

		test.Error(t, cfg.ValidateWithContext(ctx))
	})
}
