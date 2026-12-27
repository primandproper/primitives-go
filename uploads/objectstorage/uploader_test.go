package objectstorage

import (
	"os"
	"testing"

	circuitbreakingcfg "github.com/primandproper/primitives-go/v3/circuitbreaking/config"
	"github.com/primandproper/primitives-go/v3/config"
	platformerrors "github.com/primandproper/primitives-go/v3/errors"
	loggingnoop "github.com/primandproper/primitives-go/v3/observability/logging/noop"

	"github.com/shoenig/test"
)

func TestConfig_ValidateWithContext(T *testing.T) {
	T.Parallel()

	T.Run("standard", func(t *testing.T) {
		t.Parallel()

		ctx := t.Context()
		cfg := &Config{
			BucketName:       t.Name(),
			Provider:         FilesystemProvider,
			FilesystemConfig: &FilesystemConfig{RootDirectory: t.Name()},
		}

		test.NoError(t, cfg.ValidateWithContext(ctx))
	})

	T.Run("with missing bucket name", func(t *testing.T) {
		t.Parallel()

		ctx := t.Context()
		cfg := &Config{
			Provider: MemoryProvider,
		}

		test.Error(t, cfg.ValidateWithContext(ctx))
	})

	T.Run("with invalid provider", func(t *testing.T) {
		t.Parallel()

		ctx := t.Context()
		cfg := &Config{
			BucketName: t.Name(),
			Provider:   "invalid_provider",
		}

		test.Error(t, cfg.ValidateWithContext(ctx))
	})

	T.Run("with s3 provider", func(t *testing.T) {
		t.Parallel()

		ctx := t.Context()
		cfg := &Config{
			BucketName: t.Name(),
			Provider:   S3Provider,
		}

		test.NoError(t, cfg.ValidateWithContext(ctx))
	})

	T.Run("with gcp provider", func(t *testing.T) {
		t.Parallel()

		ctx := t.Context()
		cfg := &Config{
			BucketName: t.Name(),
			Provider:   GCPCloudStorageProvider,
		}

		test.NoError(t, cfg.ValidateWithContext(ctx))
	})

	T.Run("with r2 provider", func(t *testing.T) {
		t.Parallel()

		ctx := t.Context()
		cfg := &Config{
			BucketName: t.Name(),
			Provider:   R2Provider,
			R2Config: &R2Config{
				AccountID:       t.Name(),
				AccessKeyID:     t.Name(),
				SecretAccessKey: config.Secret(t.Name()),
			},
		}

		test.NoError(t, cfg.ValidateWithContext(ctx))
	})

	T.Run("with r2 provider missing config", func(t *testing.T) {
		t.Parallel()

		ctx := t.Context()
		cfg := &Config{
			BucketName: t.Name(),
			Provider:   R2Provider,
		}

		test.Error(t, cfg.ValidateWithContext(ctx))
	})

	T.Run("with backblaze b2 provider", func(t *testing.T) {
		t.Parallel()

		ctx := t.Context()
		cfg := &Config{
			BucketName: t.Name(),
			Provider:   BackblazeB2Provider,
			BackblazeB2Config: &BackblazeB2Config{
				ApplicationKeyID: t.Name(),
				ApplicationKey:   config.Secret(t.Name()),
				Region:           t.Name(),
			},
		}

		test.NoError(t, cfg.ValidateWithContext(ctx))
	})

	T.Run("with backblaze b2 provider missing config", func(t *testing.T) {
		t.Parallel()

		ctx := t.Context()
		cfg := &Config{
			BucketName: t.Name(),
			Provider:   BackblazeB2Provider,
		}

		test.Error(t, cfg.ValidateWithContext(ctx))
	})

	T.Run("with memory provider", func(t *testing.T) {
		t.Parallel()

		ctx := t.Context()
		cfg := &Config{
			BucketName: t.Name(),
			Provider:   MemoryProvider,
		}

		test.NoError(t, cfg.ValidateWithContext(ctx))
	})

	T.Run("with filesystem provider missing config", func(t *testing.T) {
		t.Parallel()

		ctx := t.Context()
		cfg := &Config{
			BucketName: t.Name(),
			Provider:   FilesystemProvider,
		}

		test.Error(t, cfg.ValidateWithContext(ctx))
	})

	T.Run("with mismatched provider sub-config is invalid", func(t *testing.T) {
		t.Parallel()

		ctx := t.Context()
		cfg := &Config{
			BucketName:       t.Name(),
			Provider:         MemoryProvider,
			FilesystemConfig: &FilesystemConfig{RootDirectory: t.Name()},
		}

		test.Error(t, cfg.ValidateWithContext(ctx))
	})
}

func TestConfig_WithDefaults(T *testing.T) {
	T.Parallel()

	T.Run("defaults the circuit breaker", func(t *testing.T) {
		t.Parallel()

		cfg := Config{BucketName: "b", Provider: MemoryProvider}.WithDefaults()

		test.EqOp(t, circuitbreakingcfg.DefaultName, cfg.CircuitBreaker.Name)
	})

	T.Run("defaults the filesystem config when it is selected", func(t *testing.T) {
		t.Parallel()

		files := &FilesystemConfig{RootDirectory: "r"}
		cfg := Config{Provider: " Filesystem ", FilesystemConfig: files}.WithDefaults()

		test.Eq(t, &FilesystemConfig{RootDirectory: "r", DirectoryMode: 0o700, FileMode: 0o600}, cfg.FilesystemConfig)
		test.Eq(t, &FilesystemConfig{RootDirectory: "r"}, files)
	})

	T.Run("leaves an unconfigured filesystem config alone", func(t *testing.T) {
		t.Parallel()

		for _, provider := range []string{MemoryProvider, FilesystemProvider} {
			cfg := Config{Provider: provider, FilesystemConfig: &FilesystemConfig{}}.WithDefaults()

			test.Eq(t, &FilesystemConfig{}, cfg.FilesystemConfig)
		}
	})

	T.Run("leaves the receiver alone", func(t *testing.T) {
		t.Parallel()

		cfg := Config{BucketName: "b", Provider: MemoryProvider}
		_ = cfg.WithDefaults()

		test.Eq(t, Config{BucketName: "b", Provider: MemoryProvider}, cfg)
	})
}

func TestNewUploadManager(T *testing.T) {
	T.Parallel()

	T.Run("standard", func(t *testing.T) {
		t.Parallel()

		ctx := t.Context()
		l := loggingnoop.NewLogger()
		cfg := &Config{
			BucketName: t.Name(),
			Provider:   MemoryProvider,
		}

		x, err := NewUploadManager(ctx, cfg, WithLogger(l))
		test.NotNil(t, x)
		test.NoError(t, err)
	})

	T.Run("leaves the config alone", func(t *testing.T) {
		t.Parallel()

		// A mixed-case provider and an unconfigured sub-config are both
		// normalized, but in the copy the constructor reads.
		empty := &R2Config{}
		cfg := &Config{
			BucketName: t.Name(),
			Provider:   " Memory ",
			R2Config:   empty,
		}

		x, err := NewUploadManager(t.Context(), cfg)
		test.NotNil(t, x)
		test.NoError(t, err)

		test.Eq(t, &Config{BucketName: t.Name(), Provider: " Memory ", R2Config: &R2Config{}}, cfg)
		test.True(t, cfg.R2Config == empty)
	})

	T.Run("with nil config", func(t *testing.T) {
		t.Parallel()

		ctx := t.Context()
		l := loggingnoop.NewLogger()

		x, err := NewUploadManager(ctx, nil, WithLogger(l))
		test.Nil(t, x)
		test.Error(t, err)
	})

	T.Run("with invalid config", func(t *testing.T) {
		t.Parallel()

		ctx := t.Context()
		l := loggingnoop.NewLogger()
		cfg := &Config{}

		x, err := NewUploadManager(ctx, cfg, WithLogger(l))
		test.Nil(t, x)
		test.Error(t, err)
	})

	T.Run("with filesystem provider", func(t *testing.T) {
		t.Parallel()

		ctx := t.Context()
		l := loggingnoop.NewLogger()
		tempDir := os.TempDir()

		cfg := &Config{
			BucketName:       t.Name(),
			Provider:         FilesystemProvider,
			FilesystemConfig: &FilesystemConfig{RootDirectory: tempDir},
		}

		x, err := NewUploadManager(ctx, cfg, WithLogger(l))
		test.NotNil(t, x)
		test.NoError(t, err)
	})

	T.Run("with bucket prefix", func(t *testing.T) {
		t.Parallel()

		ctx := t.Context()
		l := loggingnoop.NewLogger()
		cfg := &Config{
			BucketName:   t.Name(),
			Provider:     MemoryProvider,
			BucketPrefix: "prefix/",
		}

		x, err := NewUploadManager(ctx, cfg, WithLogger(l))
		test.NotNil(t, x)
		test.NoError(t, err)
	})

	T.Run("with selectBucket error", func(t *testing.T) {
		t.Parallel()

		ctx := t.Context()
		l := loggingnoop.NewLogger()
		cfg := &Config{
			BucketName: t.Name(),
			Provider:   GCPCloudStorageProvider,
		}

		x, err := NewUploadManager(ctx, cfg, WithLogger(l))
		test.Nil(t, x)
		test.Error(t, err)
	})
}

func TestUploader_selectBucket(T *testing.T) {
	T.Parallel()

	T.Run("s3 happy path", func(t *testing.T) {
		t.Parallel()

		ctx := t.Context()
		u := &Uploader{}
		cfg := &Config{
			BucketName: t.Name(),
			Provider:   S3Provider,
		}

		test.NoError(t, u.selectBucket(ctx, cfg))
	})

	T.Run("memory provider", func(t *testing.T) {
		t.Parallel()

		ctx := t.Context()
		u := &Uploader{}
		cfg := &Config{
			BucketName: t.Name(),
			Provider:   MemoryProvider,
		}

		test.NoError(t, u.selectBucket(ctx, cfg))
	})

	T.Run("r2 happy path", func(t *testing.T) {
		t.Parallel()

		ctx := t.Context()
		u := &Uploader{}
		cfg := &Config{
			BucketName: t.Name(),
			Provider:   R2Provider,
			R2Config: &R2Config{
				AccountID:       t.Name(),
				AccessKeyID:     t.Name(),
				SecretAccessKey: config.Secret(t.Name()),
			},
		}

		test.NoError(t, u.selectBucket(ctx, cfg))
	})

	T.Run("r2 with nil config", func(t *testing.T) {
		t.Parallel()

		ctx := t.Context()
		u := &Uploader{}
		cfg := &Config{
			BucketName: t.Name(),
			Provider:   R2Provider,
			R2Config:   nil,
		}

		test.Error(t, u.selectBucket(ctx, cfg))
	})

	T.Run("backblaze b2 happy path", func(t *testing.T) {
		t.Parallel()

		ctx := t.Context()
		u := &Uploader{}
		cfg := &Config{
			BucketName: t.Name(),
			Provider:   BackblazeB2Provider,
			BackblazeB2Config: &BackblazeB2Config{
				ApplicationKeyID: t.Name(),
				ApplicationKey:   config.Secret(t.Name()),
				Region:           t.Name(),
			},
		}

		test.NoError(t, u.selectBucket(ctx, cfg))
	})

	T.Run("backblaze b2 with nil config", func(t *testing.T) {
		t.Parallel()

		ctx := t.Context()
		u := &Uploader{}
		cfg := &Config{
			BucketName:        t.Name(),
			Provider:          BackblazeB2Provider,
			BackblazeB2Config: nil,
		}

		test.Error(t, u.selectBucket(ctx, cfg))
	})

	T.Run("filesystem happy path", func(t *testing.T) {
		t.Parallel()

		tempDir := os.TempDir()

		ctx := t.Context()
		u := &Uploader{}
		cfg := &Config{
			BucketName: t.Name(),
			Provider:   FilesystemProvider,
			FilesystemConfig: &FilesystemConfig{
				RootDirectory: tempDir,
			},
		}

		test.NoError(t, u.selectBucket(ctx, cfg))
	})

	T.Run("filesystem with nil config", func(t *testing.T) {
		t.Parallel()

		ctx := t.Context()
		u := &Uploader{}
		cfg := &Config{
			BucketName:       t.Name(),
			Provider:         FilesystemProvider,
			FilesystemConfig: nil,
		}

		test.Error(t, u.selectBucket(ctx, cfg))
	})

	T.Run("memory provider with bucket prefix", func(t *testing.T) {
		t.Parallel()

		ctx := t.Context()
		u := &Uploader{}
		cfg := &Config{
			BucketName:   t.Name(),
			Provider:     MemoryProvider,
			BucketPrefix: "my-prefix/",
		}

		test.NoError(t, u.selectBucket(ctx, cfg))
		test.NotNil(t, u.bucket)
	})

	T.Run("unknown provider returns an error", func(t *testing.T) {
		t.Parallel()

		ctx := t.Context()
		u := &Uploader{}
		cfg := &Config{
			BucketName: t.Name(),
			Provider:   "something_unknown",
		}

		test.ErrorIs(t, u.selectBucket(ctx, cfg), platformerrors.ErrUnknownProvider)
	})

	T.Run("gcp provider fails without credentials", func(t *testing.T) {
		t.Parallel()

		ctx := t.Context()
		u := &Uploader{}
		cfg := &Config{
			BucketName: t.Name(),
			Provider:   GCPCloudStorageProvider,
		}

		test.Error(t, u.selectBucket(ctx, cfg))
	})

	T.Run("filesystem with invalid root directory", func(t *testing.T) {
		t.Parallel()

		ctx := t.Context()
		u := &Uploader{}
		cfg := &Config{
			BucketName:       t.Name(),
			Provider:         FilesystemProvider,
			FilesystemConfig: &FilesystemConfig{RootDirectory: string([]byte{0x00})},
		}

		test.Error(t, u.selectBucket(ctx, cfg))
	})
}
