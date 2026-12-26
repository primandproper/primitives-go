package healthcheck

import (
	"context"
	"sync"
	"sync/atomic"
	"testing"
	"testing/synctest"
	"time"

	platformerrors "github.com/primandproper/primitives-go/v3/errors"
	"github.com/primandproper/primitives-go/v3/observability/logging"

	"github.com/shoenig/test"
	"github.com/shoenig/test/must"
)

func TestNewRegistry_InvalidDurations(T *testing.T) {
	T.Parallel()

	for name, opt := range map[string]Option{
		"negative interval": WithMinInterval(-time.Second),
		"zero timeout":      WithCheckTimeout(0),
		"negative timeout":  WithCheckTimeout(-time.Second),
	} {
		T.Run(name, func(t *testing.T) {
			t.Parallel()

			registry, err := NewRegistry(opt)
			test.Nil(t, registry)
			test.Error(t, err)
		})
	}
}

// unrenderableError panics in Error when nil, and unwalkableError in Unwrap.
type (
	unrenderableError struct{ message string }
	unwalkableError   struct{ cause error }
)

func (e *unrenderableError) Error() string { return e.message }

func (*unwalkableError) Error() string { return "unwalkable" }

func (e *unwalkableError) Unwrap() error { return e.cause }

func TestCheckerRegistry_Panics(T *testing.T) {
	T.Parallel()

	T.Run("a panicking checker is down, and the others still answer", func(t *testing.T) {
		t.Parallel()

		logger := newRecordingLogger()

		registry, err := NewRegistry(WithLogger(logger))
		must.NoError(t, err)

		registry.Register(&mockChecker{name: "fine"})
		registry.Register(&mockChecker{name: "broken", checkFn: func(context.Context) error { panic("kaboom") }})

		result := registry.CheckAll(t.Context())
		test.EqOp(t, StatusDown, result.Status)
		test.EqOp(t, StatusUp, result.Components["fine"].Status)
		test.EqOp(t, StatusDown, result.Components["broken"].Status)

		// The stack is the only thing that says where, and the recovery is what
		// kept the runtime from printing it.
		failures := linesAt(logger.recorded(), logging.ErrorLevel)
		must.SliceLen(t, 1, failures)
		test.StrContains(t, stringValue(t, failures[0], panicStackKey), "TestCheckerRegistry_Panics")
	})

	T.Run("a typed-nil checker is down under its type's name", func(t *testing.T) {
		t.Parallel()

		var checker *DatabaseChecker

		registry := newTestRegistry(t)
		registry.Register(checker)

		result := registry.CheckAll(t.Context())
		test.EqOp(t, StatusDown, result.Status)
		test.EqOp(t, StatusDown, result.Components["*healthcheck.DatabaseChecker"].Status)
	})

	for name, unreadable := range map[string]error{
		"a typed-nil error that cannot be rendered is down":  (*unrenderableError)(nil),
		"a typed-nil error that cannot be unwrapped is down": (*unwalkableError)(nil),
	} {
		T.Run(name, func(t *testing.T) {
			t.Parallel()

			logger := newRecordingLogger()

			registry, err := NewRegistry(WithLogger(logger))
			must.NoError(t, err)

			registry.Register(&mockChecker{name: "fine"})
			registry.Register(&mockChecker{name: "broken", checkFn: func(context.Context) error { return unreadable }})

			result := registry.CheckAll(t.Context())
			test.EqOp(t, StatusDown, result.Status)
			test.EqOp(t, StatusUp, result.Components["fine"].Status)
			test.EqOp(t, StatusDown, result.Components["broken"].Status)
			test.StrContains(t, result.Components["broken"].Message, "nil pointer dereference")

			failures := linesAt(logger.recorded(), logging.ErrorLevel)
			must.SliceLen(t, 1, failures)
			test.StrContains(t, stringValue(t, failures[0], panicStackKey), "readable")
		})
	}
}

// countingChecker counts its calls, each taking delay.
func countingChecker(name string, calls *atomic.Int64, delay time.Duration) *mockChecker {
	return &mockChecker{name: name, checkFn: func(context.Context) error {
		calls.Add(1)
		time.Sleep(delay)

		return nil
	}}
}

func TestCheckerRegistry_MinInterval(T *testing.T) {
	T.Parallel()

	T.Run("concurrent calls share one run", func(t *testing.T) {
		t.Parallel()

		synctest.Test(t, func(t *testing.T) {
			var first, second atomic.Int64

			registry := newTestRegistry(t)
			registry.Register(countingChecker("a", &first, 10*time.Millisecond))
			registry.Register(countingChecker("b", &second, 0))

			var wg sync.WaitGroup
			for range 100 {
				wg.Go(func() {
					test.EqOp(t, StatusUp, registry.CheckAll(t.Context()).Status)
				})
			}
			wg.Wait()

			test.EqOp(t, 1, first.Load())
			test.EqOp(t, 1, second.Load())
		})
	})

	T.Run("the checkers run again once the interval has passed", func(t *testing.T) {
		t.Parallel()

		synctest.Test(t, func(t *testing.T) {
			var calls atomic.Int64

			registry := newTestRegistry(t)
			registry.Register(countingChecker("a", &calls, 0))

			registry.CheckAll(t.Context())
			time.Sleep(DefaultMinInterval - time.Nanosecond)
			registry.CheckAll(t.Context())
			test.EqOp(t, 1, calls.Load())

			time.Sleep(time.Nanosecond)
			registry.CheckAll(t.Context())
			test.EqOp(t, 2, calls.Load())
		})
	})

	T.Run("a newly registered checker does not wait out the interval", func(t *testing.T) {
		t.Parallel()

		registry := newTestRegistry(t)
		registry.CheckAll(t.Context())
		registry.Register(&mockChecker{name: "late"})

		test.MapContainsKey(t, registry.CheckAll(t.Context()).Components, "late")
	})

	T.Run("a caller's edits do not reach the next caller", func(t *testing.T) {
		t.Parallel()

		registry := newTestRegistry(t)
		registry.Register(&mockChecker{name: "a"})

		clear(registry.CheckAll(t.Context()).Components)

		test.MapLen(t, 1, registry.CheckAll(t.Context()).Components)
	})

	T.Run("a caller that gives up does not spoil the run for the rest", func(t *testing.T) {
		t.Parallel()

		synctest.Test(t, func(t *testing.T) {
			registry := newTestRegistry(t)
			registry.Register(&mockChecker{name: "a", checkFn: func(ctx context.Context) error {
				select {
				case <-time.After(time.Second):
					return nil
				case <-ctx.Done():
					return ctx.Err()
				}
			}})

			// This caller starts the run, and leaves halfway through it.
			ctx, cancel := context.WithTimeout(t.Context(), time.Second/2)
			defer cancel()

			start := time.Now()
			result := registry.CheckAll(ctx)
			test.EqOp(t, time.Second/2, time.Since(start))
			test.EqOp(t, StatusDown, result.Status)
			test.EqOp(t, StatusDown, result.Components["a"].Status)

			test.EqOp(t, StatusUp, registry.CheckAll(t.Context()).Status)
			test.EqOp(t, time.Second, time.Since(start))
		})
	})
}

func TestCheckerRegistry_CheckTimeout(T *testing.T) {
	T.Parallel()

	T.Run("a slow checker is down after the timeout, whether or not it honors its context", func(t *testing.T) {
		t.Parallel()

		synctest.Test(t, func(t *testing.T) {
			var calls atomic.Int64

			const timeout = 2 * time.Second

			registry, err := NewRegistry(WithCheckTimeout(timeout), WithMinInterval(0))
			must.NoError(t, err)

			registry.Register(&mockChecker{name: "polite", checkFn: func(ctx context.Context) error {
				<-ctx.Done()

				return platformerrors.Wrap(ctx.Err(), "pinging")
			}})
			registry.Register(countingChecker("stubborn", &calls, time.Minute))

			start := time.Now()
			result := registry.CheckAll(t.Context())
			test.EqOp(t, timeout, time.Since(start))
			test.EqOp(t, StatusDown, result.Components["polite"].Status)
			test.EqOp(t, StatusDown, result.Components["stubborn"].Status)

			// A check that is stuck is waited on again rather than started again,
			// or every run would strand another goroutine.
			registry.CheckAll(t.Context())
			test.EqOp(t, 1, calls.Load())

			// Once it returns, the component is checked afresh.
			time.Sleep(time.Minute)
			registry.CheckAll(t.Context())
			test.EqOp(t, 2, calls.Load())

			// Let the last call finish before the bubble closes.
			time.Sleep(time.Minute)
		})
	})

	T.Run("a checker that always overruns is never up", func(t *testing.T) {
		t.Parallel()

		synctest.Test(t, func(t *testing.T) {
			var calls atomic.Int64

			const delay = 8 * time.Second

			registry := newTestRegistry(t)
			registry.Register(countingChecker("slow", &calls, delay))

			// Often enough to land before, on and after the call's return.
			for range 30 {
				test.EqOp(t, StatusDown, registry.CheckAll(t.Context()).Status)
				time.Sleep(time.Second)
			}

			test.Greater(t, 1, calls.Load())

			// Let the last call finish before the bubble closes.
			time.Sleep(delay)
		})
	})

	T.Run("a late failure is not reported once the checker can be called again", func(t *testing.T) {
		t.Parallel()

		synctest.Test(t, func(t *testing.T) {
			var calls atomic.Int64

			const (
				timeout = 5 * time.Second
				unwind  = 2 * time.Second
			)

			registry, err := NewRegistry(WithCheckTimeout(timeout))
			must.NoError(t, err)

			// Down for the first call only, which takes a while to give up.
			registry.Register(&mockChecker{name: "recovers", checkFn: func(ctx context.Context) error {
				if calls.Add(1) > 1 {
					return nil
				}

				<-ctx.Done()
				time.Sleep(unwind)

				return ctx.Err()
			}})

			test.EqOp(t, StatusDown, registry.CheckAll(t.Context()).Status)

			// Still unwinding: down, and without waiting to be told so.
			time.Sleep(DefaultMinInterval)
			start := time.Now()
			test.EqOp(t, StatusDown, registry.CheckAll(t.Context()).Status)
			test.EqOp(t, 0, time.Since(start))

			time.Sleep(unwind)
			test.EqOp(t, StatusUp, registry.CheckAll(t.Context()).Status)
			test.EqOp(t, 2, calls.Load())
		})
	})
}
