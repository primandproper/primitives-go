package segment

import (
	"context"
	"errors"
	"testing"
	"testing/synctest"
	"time"

	"github.com/primandproper/primitives-go/v3/analytics"
	cbnoop "github.com/primandproper/primitives-go/v3/circuitbreaking/noop"

	"github.com/samber/do/v2"
	segment "github.com/segmentio/analytics-go/v3"
	"github.com/shoenig/test"
	"github.com/shoenig/test/must"
)

// stubClient stands in for the vendor client, whose Close is the final flush.
type stubClient struct {
	segment.Client
	flush  func() error
	closes int
}

func (c *stubClient) Close() error {
	c.closes++
	return c.flush()
}

// newStubbedReporter builds a reporter whose client is a stub.
func newStubbedReporter(t *testing.T, flush func() error) (*EventReporter, *stubClient) {
	t.Helper()

	r, err := NewEventReporter(t.Name(), cbnoop.NewCircuitBreaker())
	must.NoError(t, err)
	must.NoError(t, r.client.Close())

	stub := &stubClient{flush: flush}
	r.client = stub

	return r, stub
}

func TestEventReporter_Shutdown(T *testing.T) {
	T.Parallel()

	T.Run("a container flushes the client when it shuts down", func(t *testing.T) {
		t.Parallel()

		r, stub := newStubbedReporter(t, func() error { return nil })

		i := do.New()
		do.Provide(i, func(do.Injector) (analytics.EventReporter, error) { return r, nil })
		must.NotNil(t, do.MustInvoke[analytics.EventReporter](i))

		report := i.ShutdownWithContext(t.Context())
		test.True(t, report.Succeed)
		test.EqOp(t, 1, stub.closes)
	})

	T.Run("reports a failed flush, every time, having flushed once", func(t *testing.T) {
		t.Parallel()

		errFlush := errors.New("flush failed")
		r, stub := newStubbedReporter(t, func() error { return errFlush })

		test.ErrorIs(t, r.Shutdown(t.Context()), errFlush)
		test.ErrorIs(t, r.Close(t.Context()), errFlush)
		test.EqOp(t, 1, stub.closes)
	})

	for name, stop := range map[string]func(*EventReporter, context.Context) error{
		"Close":    (*EventReporter).Close,
		"Shutdown": (*EventReporter).Shutdown,
	} {
		T.Run(name+" returns at the deadline of a slow flush", func(t *testing.T) {
			t.Parallel()

			// The real client's goroutines stay outside the bubble.
			r, _ := newStubbedReporter(t, nil)

			synctest.Test(t, func(t *testing.T) {
				r.client = &stubClient{flush: func() error {
					time.Sleep(time.Hour)
					return nil
				}}

				ctx, cancel := context.WithTimeout(t.Context(), time.Second)
				defer cancel()

				start := time.Now()
				test.ErrorIs(t, stop(r, ctx), context.DeadlineExceeded)
				test.EqOp(t, time.Second, time.Since(start))

				// The flush was left running rather than abandoned.
				test.NoError(t, stop(r, t.Context()))
				test.EqOp(t, time.Hour, time.Since(start))
			})
		})
	}
}

func TestNewEventReporter_NilCircuitBreaker(t *testing.T) {
	t.Parallel()

	r, err := NewEventReporter(t.Name(), nil)
	must.NoError(t, err)

	sdkClient := r.client
	t.Cleanup(func() { test.NoError(t, sdkClient.Close()) })
	r.client = acceptingClient{}

	test.NoError(t, r.AddUser(t.Context(), "user", nil))
	test.NoError(t, r.EventOccurred(t.Context(), "event", "user", nil))
	test.NoError(t, r.EventOccurredAnonymous(t.Context(), "event", "anonymous", nil))
}

// acceptingClient buffers nothing and sends nothing.
type acceptingClient struct{ segment.Client }

func (acceptingClient) Enqueue(segment.Message) error { return nil }
