package teardown_test

import (
	"context"
	"errors"
	"sync"
	"sync/atomic"
	"testing"
	"testing/synctest"
	"time"

	"github.com/primandproper/primitives-go/v3/internal/teardown"

	"github.com/shoenig/test"
)

func TestOnce_Do(T *testing.T) {
	T.Parallel()

	T.Run("releases once and reports the result to every caller", func(t *testing.T) {
		t.Parallel()

		var (
			once     teardown.Once
			releases atomic.Int64
			wg       sync.WaitGroup
		)
		errRelease := errors.New("release failed")

		for range 10 {
			wg.Go(func() {
				test.ErrorIs(t, once.Do(t.Context(), func() error {
					releases.Add(1)
					return errRelease
				}), errRelease)
			})
		}
		wg.Wait()

		test.EqOp(t, 1, releases.Load())
	})

	T.Run("returns when the context is done, and can be waited on again", func(t *testing.T) {
		t.Parallel()

		synctest.Test(t, func(t *testing.T) {
			var once teardown.Once
			release := func() error {
				time.Sleep(time.Minute)
				return nil
			}

			ctx, cancel := context.WithTimeout(t.Context(), time.Second)
			defer cancel()

			start := time.Now()
			test.ErrorIs(t, once.Do(ctx, release), context.DeadlineExceeded)
			test.EqOp(t, time.Second, time.Since(start))

			test.NoError(t, once.Do(t.Context(), release))
			test.EqOp(t, time.Minute, time.Since(start))

			// Finished, so a context that is already done no longer matters.
			test.NoError(t, once.Do(ctx, release))
		})
	})

	T.Run("releases even when the context is already done", func(t *testing.T) {
		t.Parallel()

		synctest.Test(t, func(t *testing.T) {
			var (
				once     teardown.Once
				released atomic.Bool
			)

			ctx, cancel := context.WithCancel(t.Context())
			cancel()

			test.ErrorIs(t, once.Do(ctx, func() error {
				time.Sleep(time.Second)
				released.Store(true)
				return nil
			}), context.Canceled)

			time.Sleep(time.Minute)
			test.True(t, released.Load())
		})
	})
}
