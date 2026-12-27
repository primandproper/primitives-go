package objectstorage

import (
	"context"
	"testing"

	circuitbreakingcfg "github.com/primandproper/primitives-go/v3/circuitbreaking/config"
	"github.com/primandproper/primitives-go/v3/identifiers"
	"github.com/primandproper/primitives-go/v3/observability"
	"github.com/primandproper/primitives-go/v3/testutils/containers"
	"github.com/primandproper/primitives-go/v3/uploads"

	"github.com/aws/aws-sdk-go-v2/aws"
	"github.com/aws/aws-sdk-go-v2/credentials"
	s3v2 "github.com/aws/aws-sdk-go-v2/service/s3"
	"github.com/shoenig/test"
	"github.com/shoenig/test/must"
	"github.com/testcontainers/testcontainers-go"
	"github.com/testcontainers/testcontainers-go/wait"
	"gocloud.dev/blob/s3blob"
)

const (
	s3MockImage  = "adobe/s3mock:4.6.0"
	s3MockBucket = "uploads"
)

func startS3Mock(ctx context.Context) (testcontainers.Container, error) {
	return testcontainers.GenericContainer(ctx, testcontainers.GenericContainerRequest{
		Started:      true,
		Image:        s3MockImage,
		ExposedPorts: []string{"9090/tcp"},
		WaitingFor:   wait.ForHTTP("/favicon.ico").WithPort("9090/tcp"),
	})
}

// testBackend checks what every backend must agree on. newUploader returns an
// Uploader with a real circuit breaker under its default settings.
func testBackend(t *testing.T, newUploader func(*testing.T) *Uploader) {
	t.Helper()

	t.Run("missing objects are not found and leave the breaker closed", func(t *testing.T) {
		t.Parallel()

		ctx := t.Context()
		u := newUploader(t)
		missing := identifiers.New()

		for range 25 {
			_, err := u.Open(ctx, missing)
			must.ErrorIs(t, err, uploads.ErrNotFound)
			_, err = u.OpenRange(ctx, missing, 0, 1)
			must.ErrorIs(t, err, uploads.ErrNotFound)
			_, err = u.Attributes(ctx, missing)
			must.ErrorIs(t, err, uploads.ErrNotFound)
			must.ErrorIs(t, u.Delete(ctx, missing), uploads.ErrNotFound)
		}

		must.NoError(t, uploads.SaveFile(ctx, u, missing, []byte("x")))
	})

	t.Run("create-only leaves an existing object alone", func(t *testing.T) {
		t.Parallel()

		ctx := t.Context()
		u := newUploader(t)
		name := identifiers.New()

		must.NoError(t, uploads.SaveFile(ctx, u, name, []byte("first"),
			uploads.WithCreateOnly(),
			uploads.WithContentType("text/plain"),
			uploads.WithContentDisposition(`attachment; filename="first.txt"`),
		))

		// More refusals than the breaker would tolerate as failures.
		for range 25 {
			must.ErrorIs(t, uploads.SaveFile(ctx, u, name, []byte("second"),
				uploads.WithCreateOnly(),
				uploads.WithContentType("text/html"),
				uploads.WithContentDisposition("inline"),
			), uploads.ErrAlreadyExists)
		}

		content, err := uploads.ReadFile(ctx, u, name)
		must.NoError(t, err)
		test.EqOp(t, "first", string(content))

		attrs, err := u.Attributes(ctx, name)
		must.NoError(t, err)
		test.EqOp(t, "text/plain", attrs.ContentType)
		test.EqOp(t, `attachment; filename="first.txt"`, attrs.ContentDisposition)

		// Without the option, Save still overwrites.
		must.NoError(t, uploads.SaveFile(ctx, u, name, []byte("third")))
		content, err = uploads.ReadFile(ctx, u, name)
		must.NoError(t, err)
		test.EqOp(t, "third", string(content))
	})
}

func TestUploader_Memory(T *testing.T) {
	T.Parallel()

	testBackend(T, func(t *testing.T) *Uploader {
		t.Helper()

		u, err := NewUploadManager(t.Context(), &Config{BucketName: "memory", Provider: MemoryProvider})
		must.NoError(t, err)

		return u
	})
}

func TestUploader_Filesystem(T *testing.T) {
	T.Parallel()

	testBackend(T, func(t *testing.T) *Uploader {
		t.Helper()

		return newFilesystemUploader(t, &FilesystemConfig{RootDirectory: t.TempDir()})
	})

	T.Run("a key beneath an object is a missing object", func(t *testing.T) {
		t.Parallel()

		ctx := t.Context()
		u := newFilesystemUploader(t, &FilesystemConfig{RootDirectory: t.TempDir()})
		must.NoError(t, uploads.SaveFile(ctx, u, "a.txt", []byte("x")))

		for range 25 {
			_, err := u.Open(ctx, "a.txt/b")
			must.ErrorIs(t, err, uploads.ErrNotFound)
		}

		exists, err := u.Exists(ctx, "a.txt/b")
		test.NoError(t, err)
		test.False(t, exists)
	})
}

func TestUploader_S3_Container(T *testing.T) {
	T.Parallel()

	containers.Run(T, startS3Mock, func(ctx context.Context, c testcontainers.Container) {
		endpoint, err := c.PortEndpoint(ctx, "9090/tcp", "http")
		must.NoError(T, err)

		client := s3v2.New(s3v2.Options{
			BaseEndpoint: aws.String(endpoint),
			Credentials:  credentials.NewStaticCredentialsProvider("test", "test", ""),
			Region:       "us-east-1",
			UsePathStyle: true,
		})
		_, err = client.CreateBucket(ctx, &s3v2.CreateBucketInput{Bucket: aws.String(s3MockBucket)})
		must.NoError(T, err)

		testBackend(T, func(t *testing.T) *Uploader {
			t.Helper()

			bucket, bucketErr := s3blob.OpenBucketV2(t.Context(), client, s3MockBucket, nil)
			must.NoError(t, bucketErr)

			cfg := circuitbreakingcfg.Config{}.WithDefaults()
			cb, cbErr := circuitbreakingcfg.NewCircuitBreaker(t.Context(), &cfg)
			must.NoError(t, cbErr)

			return newTestUploader(t, bucket, observability.NewObserverForTest(t.Name()), cb)
		})
	})
}
