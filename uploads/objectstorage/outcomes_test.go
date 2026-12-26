package objectstorage

import (
	"context"
	"testing"

	circuitbreakingmock "github.com/primandproper/primitives-go/v3/circuitbreaking/mock"
	"github.com/primandproper/primitives-go/v3/observability"

	"github.com/shoenig/test"
	"github.com/shoenig/test/must"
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

type readerFunc func([]byte) (int, error)

func (f readerFunc) Read(b []byte) (int, error) { return f(b) }
