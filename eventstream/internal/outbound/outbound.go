// Package outbound is the bounded queue and writer goroutine that stand between a
// publisher and one client's connection, shared by the SSE and WebSocket streams.
//
// It exists so that sending never waits on a client. A frame is queued or refused
// at once, and the only goroutine a client that stops reading can hold up is its
// own.
package outbound

import (
	"context"
	"sync"
	"time"

	"github.com/primandproper/primitives-go/v3/errors"
	"github.com/primandproper/primitives-go/v3/eventstream"
	"github.com/primandproper/primitives-go/v3/observability/logging"
	"github.com/primandproper/primitives-go/v3/observability/metrics"
)

const (
	// Capacity is how many frames a client can fall behind by before its stream is
	// closed.
	Capacity = 256
	// WriteWait is how long a single write to a client may take.
	WriteWait = 10 * time.Second
	// drainWait is how long Close gives a client to take what is already queued.
	drainWait = time.Second
)

// ErrClosed is returned by Send once the queue has stopped accepting frames.
var ErrClosed = errors.New("stream closed")

// Sink is the connection a Queue writes to.
type Sink interface {
	// Write delivers one frame, taking no longer than WriteWait. Only the queue's
	// writer goroutine calls it.
	Write(frame []byte) error
	// Interrupt makes a Write in progress, and every later one, fail promptly. It is
	// called from other goroutines while Write runs, but never once the writer
	// goroutine has finished. It must not wait for the client: the queue's lock is
	// held while it runs, and Send needs that lock.
	Interrupt()
}

// Queue is a bounded queue of frames and the goroutine that writes them to a Sink.
type Queue struct {
	sink      Sink
	logger    logging.Logger
	overflows metrics.Int64Counter
	frames    chan []byte
	// done closes when the queue stops accepting frames.
	done chan struct{}
	// exited closes when the writer goroutine has finished with the sink.
	exited chan struct{}
	mu     sync.Mutex
	// closed is set with done.
	closed bool
	// abandoned tells the writer to leave what is still queued unwritten.
	abandoned bool
	// finished is set with exited. Interrupt is only called while it is false, under
	// mu, so a sink is never touched after Close has returned.
	finished bool
}

// New starts a Queue writing to sink.
func New(sink Sink, logger logging.Logger, overflows metrics.Int64Counter) *Queue {
	q := &Queue{
		sink:      sink,
		logger:    logger,
		overflows: overflows,
		frames:    make(chan []byte, Capacity),
		done:      make(chan struct{}),
		exited:    make(chan struct{}),
	}

	go q.run()

	return q
}

// NewOverflowCounter builds the counter of streams closed because their queue
// filled. An instrument that cannot be created is logged and replaced with one that
// records nothing, so the constructors that call this stay infallible.
func NewOverflowCounter(mp metrics.Provider, name string, logger logging.Logger) metrics.Int64Counter {
	counterName := name + "_queue_overflows"

	counter, err := metrics.EnsureMetricsProvider(mp).NewInt64Counter(counterName)
	if err == nil {
		return counter
	}

	logger.Error("creating queue overflow counter", err)

	// The noop provider only fails on a name OpenTelemetry would refuse.
	counter, err = metrics.EnsureMetricsProvider(nil).NewInt64Counter(counterName)
	if err != nil {
		logger.Error("creating noop queue overflow counter", err)
	}

	return counter
}

// Send queues a frame without waiting for the client. The queue keeps the slice.
//
// A frame that does not fit closes the queue and returns
// eventstream.ErrSendQueueFull: the client has stopped keeping up, and dropping
// single events would leave it with a gap it cannot see.
func (q *Queue) Send(ctx context.Context, frame []byte) error {
	if err := ctx.Err(); err != nil {
		return err
	}

	q.mu.Lock()
	defer q.mu.Unlock()

	if q.closed {
		return ErrClosed
	}

	select {
	case q.frames <- frame:
		return nil
	default:
	}

	q.overflows.Add(ctx, 1)
	q.stopLocked()
	q.interruptLocked()

	return eventstream.ErrSendQueueFull
}

// Done returns a channel that closes when the queue stops accepting frames.
func (q *Queue) Done() <-chan struct{} { return q.done }

// Abandon stops the queue and discards what it holds, for a client that has gone.
// It neither waits for the writer nor touches the sink.
func (q *Queue) Abandon() {
	q.mu.Lock()
	defer q.mu.Unlock()

	q.stopLocked()
	q.abandoned = true
}

// Close stops the queue, gives the client a moment to take what is already queued,
// and returns once the writer goroutine has finished with the sink. A client that
// does not take it in time is interrupted. Closing more than once is harmless, and
// every call waits.
func (q *Queue) Close() {
	q.mu.Lock()
	q.stopLocked()
	q.mu.Unlock()

	timer := time.NewTimer(drainWait)
	defer timer.Stop()

	select {
	case <-q.exited:
		return
	case <-timer.C:
	}

	q.mu.Lock()
	q.interruptLocked()
	q.mu.Unlock()

	<-q.exited
}

func (q *Queue) stopLocked() {
	if !q.closed {
		q.closed = true
		close(q.done)
	}
}

func (q *Queue) interruptLocked() {
	q.abandoned = true
	if !q.finished {
		q.sink.Interrupt()
	}
}

func (q *Queue) run() {
	defer func() {
		q.mu.Lock()
		defer q.mu.Unlock()

		q.finished = true
		close(q.exited)
	}()

	for {
		select {
		case frame := <-q.frames:
			if !q.write(frame) {
				return
			}
		case <-q.done:
			// Nothing is added once done is closed, so an empty queue stays empty.
			for {
				select {
				case frame := <-q.frames:
					if !q.write(frame) {
						return
					}
				default:
					return
				}
			}
		}
	}
}

// write delivers one frame and reports whether the writer should carry on. A failed
// write ends the stream: the connection is broken, and part of a frame may already
// be on it.
func (q *Queue) write(frame []byte) bool {
	q.mu.Lock()
	abandoned := q.abandoned
	q.mu.Unlock()

	if abandoned {
		return false
	}

	err := q.sink.Write(frame)
	if err == nil {
		return true
	}

	q.mu.Lock()
	defer q.mu.Unlock()

	// A failure after the queue stopped is the expected end of a connection that is
	// already being torn down.
	if !q.closed {
		q.logger.Error("writing event to client", err)
	}

	q.stopLocked()
	q.interruptLocked()

	return false
}
