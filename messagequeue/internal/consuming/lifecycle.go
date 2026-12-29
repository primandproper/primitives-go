// Package consuming holds the halves of a messagequeue.Consumer that do not
// depend on the broker: the single-use lifecycle, the bound on concurrent
// handlers, and everything that happens around one call to a handler.
//
// Each is one contract stated by messagequeue rather than a translation to a
// vendor's API, which is why the providers share it instead of each writing it.
package consuming

import (
	"context"
	"sync"

	"github.com/primandproper/primitives-go/v3/errors"
	"github.com/primandproper/primitives-go/v3/messagequeue"
)

// Lifecycle makes a consumer single-use and closable. Build one with
// NewLifecycle.
type Lifecycle struct {
	cancel  context.CancelFunc
	done    chan struct{}
	release func()
	evict   func()

	releaseOnce sync.Once
	evictOnce   sync.Once

	mu      sync.Mutex
	started bool
	closed  bool
}

// NewLifecycle builds a Lifecycle.
//
// release frees what the consumer holds at the broker, and runs once, when
// Consume returns or when a consumer that never consumed is closed. evict takes
// the consumer out of its provider's cache, and runs once, only when Close has
// seen Consume return. Either may be nil.
func NewLifecycle(release, evict func()) *Lifecycle {
	if release == nil {
		release = func() {}
	}

	if evict == nil {
		evict = func() {}
	}

	return &Lifecycle{done: make(chan struct{}), release: release, evict: evict}
}

// Run is the body of Consume. It runs loop once, on a context that ends when ctx
// does or when Close is called, and returns the reason it stopped. loop must not
// return until every handler it started has.
func (l *Lifecycle) Run(ctx context.Context, loop func(ctx context.Context) error) error {
	loopCtx, cancel := context.WithCancel(ctx)
	defer cancel()

	if err := l.start(cancel); err != nil {
		return err
	}

	defer close(l.done)
	defer l.releaseOnce.Do(l.release)

	err := loop(loopCtx)

	switch {
	case ctx.Err() != nil:
		return ctx.Err()
	case loopCtx.Err() != nil:
		// Nothing but Close cancels loopCtx while ctx is live.
		return messagequeue.ErrConsumerClosed
	case err == nil:
		return errors.New("consumer stopped without a reason")
	default:
		return err
	}
}

func (l *Lifecycle) start(cancel context.CancelFunc) error {
	l.mu.Lock()
	defer l.mu.Unlock()

	switch {
	case l.closed:
		return messagequeue.ErrConsumerClosed
	case l.started:
		return messagequeue.ErrConsumerAlreadyStarted
	}

	l.started = true
	l.cancel = cancel

	return nil
}

// Close is the body of the consumer's Close.
func (l *Lifecycle) Close(ctx context.Context) error {
	l.mu.Lock()
	l.closed = true
	started, cancel := l.started, l.cancel
	l.mu.Unlock()

	if started {
		cancel()

		// Checked on its own first, so that a consumer which has already
		// stopped closes cleanly under a context that is already done.
		select {
		case <-l.done:
		default:
			select {
			case <-l.done:
			case <-ctx.Done():
				return errors.Wrap(ctx.Err(), "waiting for the consumer to stop")
			}
		}
	}

	l.releaseOnce.Do(l.release)
	l.evictOnce.Do(l.evict)

	return nil
}

// Limiter bounds how many handlers run at once. Build one with NewLimiter.
type Limiter struct {
	slots chan struct{}
	wg    sync.WaitGroup
}

// NewLimiter builds a Limiter with n slots.
func NewLimiter(n int) *Limiter {
	return &Limiter{slots: make(chan struct{}, n)}
}

// Acquire waits for a free slot. Consumers acquire before they receive, so that
// a message is not taken off the broker with nobody to handle it.
func (l *Limiter) Acquire(ctx context.Context) error {
	// A select picks at random among ready cases, so without this a canceled
	// consumer with a free slot would go on to handle another message.
	if err := ctx.Err(); err != nil {
		return err
	}

	select {
	case l.slots <- struct{}{}:
		return nil
	case <-ctx.Done():
		return ctx.Err()
	}
}

// Release gives back a slot that was acquired and not passed to Go.
func (l *Limiter) Release() { <-l.slots }

// Go runs fn in the slot the caller acquired, and frees it when fn returns.
func (l *Limiter) Go(fn func()) {
	l.wg.Go(func() {
		defer l.Release()

		fn()
	})
}

// Wait blocks until every fn passed to Go has returned.
func (l *Limiter) Wait() { l.wg.Wait() }
