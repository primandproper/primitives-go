package objectstorage

import (
	"context"
	"net/http"
	"strings"
	"testing"
	"time"

	circuitbreakingmock "github.com/primandproper/primitives-go/v3/circuitbreaking/mock"
	"github.com/primandproper/primitives-go/v3/observability"
	"github.com/primandproper/primitives-go/v3/uploads"

	"github.com/shoenig/test"
	"github.com/shoenig/test/must"
	"gocloud.dev/blob"
	"gocloud.dev/blob/memblob"
)

func TestUploader_ReportsOneOutcomePerCall(T *testing.T) {
	T.Parallel()

	operations := map[string]func(context.Context, *Uploader) error{
		"Open": func(ctx context.Context, u *Uploader) error {
			_, err := u.Open(ctx, "missing.txt")
			return err
		},
		"Delete": func(ctx context.Context, u *Uploader) error { return u.Delete(ctx, "missing.txt") },
		"Attributes": func(ctx context.Context, u *Uploader) error {
			_, err := u.Attributes(ctx, "missing.txt")
			return err
		},
	}

	for name, call := range operations {
		T.Run(name+" of a missing object proves the backend answered", func(t *testing.T) {
			t.Parallel()

			cb := &circuitbreakingmock.CircuitBreakerMock{
				CannotProceedFunc: func() bool { return false },
				SucceededFunc:     func() {},
				FailedFunc:        func() {},
			}
			u := newTestUploader(t, memblob.OpenBucket(&memblob.Options{}), observability.NewObserverForTest(t.Name()), cb)

			must.Error(t, call(t.Context(), u))
			test.SliceLen(t, 1, cb.SucceededCalls())
			test.SliceLen(t, 0, cb.FailedCalls())
		})
	}

	T.Run("Save canceled by the caller is not a failure", func(t *testing.T) {
		t.Parallel()

		cb := &circuitbreakingmock.CircuitBreakerMock{
			CannotProceedFunc: func() bool { return false },
			SucceededFunc:     func() {},
			FailedFunc:        func() {},
		}
		u := newTestUploader(t, memblob.OpenBucket(&memblob.Options{}), observability.NewObserverForTest(t.Name()), cb)

		ctx, cancel := context.WithCancel(t.Context())
		t.Cleanup(cancel)

		// The caller goes away while its own body is being read.
		must.ErrorIs(t, u.Save(ctx, "greeting.txt", readerFunc(func([]byte) (int, error) {
			cancel()
			return 0, ctx.Err()
		})), context.Canceled)
		test.SliceLen(t, 1, cb.SucceededCalls())
		test.SliceLen(t, 0, cb.FailedCalls())
	})
}

func TestUploader_RefusedInputIsNotAFailure(T *testing.T) {
	T.Parallel()

	const badKey = "\xff"

	signedURL := func(path string, opts uploads.SignedURLOptions) func(context.Context, *Uploader) error {
		return func(ctx context.Context, u *Uploader) error {
			_, err := u.SignedURL(ctx, path, &opts)
			return err
		}
	}

	for _, tc := range []struct {
		call func(context.Context, *Uploader) error
		name string
	}{
		{name: "Save with an invalid key", call: func(ctx context.Context, u *Uploader) error {
			return u.Save(ctx, badKey, strings.NewReader("x"))
		}},
		{name: "Save with a malformed content type", call: func(ctx context.Context, u *Uploader) error {
			return u.Save(ctx, "a.txt", strings.NewReader("x"), uploads.WithContentType("text/"))
		}},
		{name: "OpenRange with a negative offset", call: func(ctx context.Context, u *Uploader) error {
			_, err := u.OpenRange(ctx, "a.txt", -1, 1)
			return err
		}},
		{name: "Open with an invalid key", call: func(ctx context.Context, u *Uploader) error {
			_, err := u.Open(ctx, badKey)
			return err
		}},
		{name: "Delete with an invalid key", call: func(ctx context.Context, u *Uploader) error { return u.Delete(ctx, badKey) }},
		{name: "Exists with an invalid key", call: func(ctx context.Context, u *Uploader) error {
			_, err := u.Exists(ctx, badKey)
			return err
		}},
		{name: "Attributes with an invalid key", call: func(ctx context.Context, u *Uploader) error {
			_, err := u.Attributes(ctx, badKey)
			return err
		}},
		{name: "SignedURL with an invalid key", call: signedURL(badKey, uploads.SignedURLOptions{})},
		{name: "SignedURL with a negative expiry", call: signedURL("a.txt", uploads.SignedURLOptions{Expiry: -time.Second})},
		{name: "SignedURL with an unsupported method", call: signedURL("a.txt", uploads.SignedURLOptions{Method: http.MethodPatch})},
		{name: "SignedURL for a GET with a content type", call: signedURL("a.txt", uploads.SignedURLOptions{ContentType: "text/plain"})},
	} {
		T.Run(tc.name, func(t *testing.T) {
			t.Parallel()

			cb := &circuitbreakingmock.CircuitBreakerMock{
				CannotProceedFunc: func() bool { return false },
				SucceededFunc:     func() {},
				FailedFunc:        func() {},
			}
			u := newTestUploader(t, memblob.OpenBucket(&memblob.Options{}), observability.NewObserverForTest(t.Name()), cb)

			must.Error(t, tc.call(t.Context(), u))
			test.SliceLen(t, 1, cb.SucceededCalls())
			test.SliceLen(t, 0, cb.FailedCalls())
		})
	}
}

func TestIsRefused(T *testing.T) {
	T.Parallel()

	T.Run("accepts a failed precondition", func(t *testing.T) {
		t.Parallel()

		ctx := t.Context()
		b := memblob.OpenBucket(&memblob.Options{})
		must.NoError(t, b.WriteAll(ctx, "a.txt", []byte("x"), nil))

		test.True(t, isRefused(b.WriteAll(ctx, "a.txt", []byte("y"), &blob.WriterOptions{IfNotExist: true})))
	})

	T.Run("leaves an uncoded error a failure", func(t *testing.T) {
		t.Parallel()

		_, err := newFailingBucket(t).ReadAll(t.Context(), "a.txt")
		must.Error(t, err)
		test.False(t, isRefused(err))
		test.False(t, isNotFound(err))
	})
}

func TestIsSigningRefused(T *testing.T) {
	T.Parallel()

	T.Run("options gocloud accepts leave the driver's error a failure", func(t *testing.T) {
		t.Parallel()

		test.False(t, isSigningRefused(&blob.SignedURLOptions{})(nil))
		test.False(t, isSigningRefused(&blob.SignedURLOptions{Method: http.MethodPut, ContentType: "text/plain"})(nil))
	})
}

func TestIsContentTypeRefused(T *testing.T) {
	T.Parallel()

	T.Run("a content type gocloud accepts leaves the driver's error a failure", func(t *testing.T) {
		t.Parallel()

		test.False(t, isContentTypeRefused("")(nil))
		test.False(t, isContentTypeRefused("text/plain; charset=utf-8")(nil))
	})
}

type readerFunc func([]byte) (int, error)

func (f readerFunc) Read(b []byte) (int, error) { return f(b) }
