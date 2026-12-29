package outbound

import (
	"context"
	"errors"
	"sync"
	"testing"
	"time"

	"github.com/primandproper/primitives-go/v3/eventstream"
	loggingnoop "github.com/primandproper/primitives-go/v3/observability/logging/noop"
	"github.com/primandproper/primitives-go/v3/observability/metrics"
	metricsmock "github.com/primandproper/primitives-go/v3/observability/metrics/mock"

	"github.com/shoenig/test"
	"github.com/shoenig/test/must"
	"go.opentelemetry.io/otel/metric"
)

var errInterrupted = errors.New("interrupted")

// stubSink records what it is given. While stalled is non-nil, a Write blocks until
// it is closed or the sink is interrupted.
type stubSink struct {
	stalled     chan struct{}
	entered     chan struct{}
	interrupted chan struct{}
	frames      []string
	once        sync.Once
	enterOnce   sync.Once
}

func newStubSink(stalled chan struct{}) *stubSink {
	return &stubSink{stalled: stalled, entered: make(chan struct{}), interrupted: make(chan struct{})}
}

func (s *stubSink) Write(frame []byte) error {
	s.enterOnce.Do(func() { close(s.entered) })

	if s.stalled != nil {
		select {
		case <-s.stalled:
		case <-s.interrupted:
			return errInterrupted
		}
	}

	s.frames = append(s.frames, string(frame))

	return nil
}

func (s *stubSink) Interrupt() { s.once.Do(func() { close(s.interrupted) }) }

// countingCounter counts what is added to it.
type countingCounter struct {
	metrics.Int64Counter
	total int64
}

func (c *countingCounter) Add(_ context.Context, incr int64, _ ...metric.AddOption) { c.total += incr }

func newQueue(t *testing.T, sink Sink) (*Queue, *countingCounter) {
	t.Helper()

	counter := &countingCounter{}
	q := New(sink, loggingnoop.NewLogger(), counter)
	t.Cleanup(q.Close)

	return q, counter
}

func isClosed(ch <-chan struct{}) bool {
	select {
	case <-ch:
		return true
	default:
		return false
	}
}

func TestQueue_Send(T *testing.T) {
	T.Parallel()

	T.Run("a full queue closes and is counted once", func(t *testing.T) {
		t.Parallel()

		ctx := t.Context()
		sink := newStubSink(make(chan struct{}))
		q, counter := newQueue(t, sink)

		// One frame is taken by the stalled writer, and the rest fill the queue.
		must.NoError(t, q.Send(ctx, []byte("x")))
		<-sink.entered
		for range Capacity {
			must.NoError(t, q.Send(ctx, []byte("x")))
		}
		must.False(t, isClosed(q.Done()))

		test.ErrorIs(t, q.Send(ctx, []byte("x")), eventstream.ErrSendQueueFull)
		test.True(t, isClosed(q.Done()))
		test.True(t, isClosed(sink.interrupted))
		test.ErrorIs(t, q.Send(ctx, []byte("x")), ErrClosed)
		test.EqOp(t, 1, counter.total)

		q.Close()
		test.SliceEmpty(t, sink.frames)
	})

	T.Run("a finished context sends nothing and leaves the queue open", func(t *testing.T) {
		t.Parallel()

		ctx, cancel := context.WithCancel(t.Context())
		cancel()
		sink := newStubSink(nil)
		q, _ := newQueue(t, sink)

		test.ErrorIs(t, q.Send(ctx, []byte("x")), context.Canceled)
		test.False(t, isClosed(q.Done()))

		q.Close()
		test.SliceEmpty(t, sink.frames)
	})
}

func TestQueue_Close(T *testing.T) {
	T.Parallel()

	T.Run("delivers what is queued, in order", func(t *testing.T) {
		t.Parallel()

		stalled := make(chan struct{})
		sink := newStubSink(stalled)
		q, _ := newQueue(t, sink)

		for _, frame := range []string{"a", "b", "c"} {
			must.NoError(t, q.Send(t.Context(), []byte(frame)))
		}
		close(stalled)
		q.Close()

		test.Eq(t, []string{"a", "b", "c"}, sink.frames)
		test.False(t, isClosed(sink.interrupted))
		q.Close()
	})

	T.Run("interrupts a client that does not take it", func(t *testing.T) {
		t.Parallel()

		sink := newStubSink(make(chan struct{}))
		q, _ := newQueue(t, sink)
		must.NoError(t, q.Send(t.Context(), []byte("a")))
		must.NoError(t, q.Send(t.Context(), []byte("b")))

		start := time.Now()
		q.Close()

		test.Less(t, WriteWait/2, time.Since(start))
		test.True(t, isClosed(sink.interrupted))
		test.SliceEmpty(t, sink.frames)
	})
}

func TestQueue_Abandon(T *testing.T) {
	T.Parallel()

	T.Run("discards the queue without touching the sink", func(t *testing.T) {
		t.Parallel()

		stalled := make(chan struct{})
		sink := newStubSink(stalled)
		q, _ := newQueue(t, sink)
		must.NoError(t, q.Send(t.Context(), []byte("a")))
		<-sink.entered
		must.NoError(t, q.Send(t.Context(), []byte("b")))

		q.Abandon()
		test.True(t, isClosed(q.Done()))
		test.False(t, isClosed(sink.interrupted))

		close(stalled)
		q.Close()
		test.Eq(t, []string{"a"}, sink.frames)
	})
}

func TestNewOverflowCounter(T *testing.T) {
	T.Parallel()

	T.Run("falls back to a working counter when the provider fails", func(t *testing.T) {
		t.Parallel()

		mp := &metricsmock.ProviderMock{
			NewInt64CounterFunc: func(name string, _ ...metric.Int64CounterOption) (metrics.Int64Counter, error) {
				test.EqOp(t, "thing_queue_overflows", name)

				return nil, errInterrupted
			},
		}

		counter := NewOverflowCounter(mp, "thing", loggingnoop.NewLogger())
		must.NotNil(t, counter)
		counter.Add(t.Context(), 1)
	})
}
