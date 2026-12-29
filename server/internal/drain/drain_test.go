package drain

import (
	"context"
	"testing"
	"time"

	"github.com/primandproper/primitives-go/v3/errors"

	"github.com/shoenig/test"
	"github.com/shoenig/test/must"
)

type contextKey struct{}

func TestServe(T *testing.T) {
	T.Parallel()

	T.Run("returns what serving returned when the context is live", func(t *testing.T) {
		t.Parallel()

		errServe := errors.New("accept failed")

		for _, want := range []error{nil, errServe} {
			err := Serve(t.Context(), time.Minute, func() error { return want }, func(context.Context) error {
				t.Error("shutdown must not be called")
				return nil
			})
			test.ErrorIs(t, err, want)
		}
	})

	T.Run("a done context shuts down with a live, bounded context", func(t *testing.T) {
		t.Parallel()

		ctx, cancel := context.WithCancel(context.WithValue(t.Context(), contextKey{}, "value"))
		stopped := make(chan struct{})

		err := Serve(ctx, time.Minute, func() error {
			cancel()
			<-stopped
			return nil
		}, func(drainCtx context.Context) error {
			test.NoError(t, drainCtx.Err())
			test.Eq[any](t, "value", drainCtx.Value(contextKey{}))

			_, bounded := drainCtx.Deadline()
			test.True(t, bounded)

			close(stopped)
			return nil
		})
		must.NoError(t, err)
	})

	T.Run("waits for the drain when serving ended as the context did", func(t *testing.T) {
		t.Parallel()

		ctx, cancel := context.WithCancel(t.Context())
		cancel()

		shutdowns := 0
		must.NoError(t, Serve(ctx, time.Minute, func() error { return nil }, func(context.Context) error {
			shutdowns++
			return nil
		}))
		test.EqOp(t, 1, shutdowns)
	})

	T.Run("a failed drain is returned even if serving never ends", func(t *testing.T) {
		t.Parallel()

		ctx, cancel := context.WithCancel(t.Context())
		cancel()

		stuck := make(chan struct{})
		t.Cleanup(func() { close(stuck) })

		err := Serve(ctx, time.Millisecond, func() error {
			<-stuck
			return nil
		}, func(drainCtx context.Context) error {
			<-drainCtx.Done()
			return drainCtx.Err()
		})
		test.ErrorIs(t, err, context.DeadlineExceeded)
	})
}
