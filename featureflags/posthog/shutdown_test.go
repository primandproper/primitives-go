package posthog

import (
	"context"
	"errors"
	"testing"
	"testing/synctest"
	"time"

	cbnoop "github.com/primandproper/primitives-go/v3/circuitbreaking/noop"
	"github.com/primandproper/primitives-go/v3/featureflags"

	"github.com/posthog/posthog-go"
	"github.com/samber/do/v2"
	"github.com/shoenig/test"
	"github.com/shoenig/test/must"
)

// stubClient stands in for the vendor client, whose Close flushes it.
type stubClient struct {
	posthog.Client
	flush  func() error
	closes int
}

func (c *stubClient) Close() error {
	c.closes++
	return c.flush()
}

// newStubbedManager builds a manager whose client is a stub.
func newStubbedManager(t *testing.T, flush func() error) (*FeatureFlagManager, *stubClient) {
	t.Helper()

	ffm := buildTestManager(t, cbnoop.NewCircuitBreaker())
	sdkClient := ffm.posthogClient
	t.Cleanup(func() { test.NoError(t, sdkClient.Close()) })

	stub := &stubClient{flush: flush}
	ffm.posthogClient = stub

	return ffm, stub
}

func TestFeatureFlagManager_Shutdown(T *testing.T) {
	T.Parallel()

	T.Run("a container closes the client when it shuts down", func(t *testing.T) {
		t.Parallel()

		ffm, stub := newStubbedManager(t, func() error { return nil })

		i := do.New()
		do.Provide(i, func(do.Injector) (featureflags.FeatureFlagManager, error) { return ffm, nil })
		must.NotNil(t, do.MustInvoke[featureflags.FeatureFlagManager](i))

		report := i.ShutdownWithContext(t.Context())
		test.True(t, report.Succeed)
		test.EqOp(t, 1, stub.closes)
	})

	T.Run("reports a failed close, every time, having closed once", func(t *testing.T) {
		t.Parallel()

		errClose := errors.New("close failed")
		ffm, stub := newStubbedManager(t, func() error { return errClose })

		test.ErrorIs(t, ffm.Shutdown(t.Context()), errClose)
		test.ErrorIs(t, ffm.Close(), errClose)
		test.EqOp(t, 1, stub.closes)
	})

	T.Run("returns at the deadline of a slow flush", func(t *testing.T) {
		t.Parallel()

		// Built outside the bubble, which the SDK's own goroutines must not join.
		ffm, _ := newStubbedManager(t, nil)
		must.NoError(t, ffm.Detach())

		synctest.Test(t, func(t *testing.T) {
			stub := &stubClient{flush: func() error {
				time.Sleep(time.Hour)
				return nil
			}}

			ctx, cancel := context.WithTimeout(t.Context(), time.Second)
			defer cancel()

			start := time.Now()
			slow := &FeatureFlagManager{posthogClient: stub, Domain: ffm.Domain}
			test.ErrorIs(t, slow.Shutdown(ctx), context.DeadlineExceeded)
			test.EqOp(t, time.Second, time.Since(start))

			// The close was left running rather than abandoned.
			test.NoError(t, slow.Shutdown(t.Context()))
			test.EqOp(t, time.Hour, time.Since(start))
		})
	})
}

func TestNewFeatureFlagManager_NilCircuitBreaker(t *testing.T) {
	t.Parallel()

	ffm := buildTestManager(t, nil)
	t.Cleanup(func() { test.NoError(t, ffm.Close()) })

	// What the flag resolves to is not the point; reaching the breaker is.
	test.NotPanic(t, func() {
		value, err := ffm.CanUseFeature(t.Context(), "flag", featureflags.EvaluationContext{TargetingKey: "user"})
		test.False(t, value, test.Sprintf("resolved with error %v", err))
	})
}
