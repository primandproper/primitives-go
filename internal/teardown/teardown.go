package teardown

import (
	"context"
	"sync"

	"github.com/primandproper/primitives-go/v3/errors"
)

// Once runs one release function at most once. The zero value is ready to use,
// and a Once must not be copied after its first use.
type Once struct {
	err  error
	done chan struct{}
	once sync.Once
}

// Do starts release if no earlier call has, and waits for it to finish or for
// ctx to be done, whichever is first. Every call that sees it finish returns the
// error it finished with.
//
// A call that gives up returns an error matching ctx's. The release is not
// stopped, because the functions this exists for take no context to stop them
// with: it goes on in its own goroutine, and a later Do can wait for it again.
// It is started even when ctx is already done, so that nothing is left
// unreleased for want of time to watch it.
func (o *Once) Do(ctx context.Context, release func() error) error {
	o.once.Do(func() {
		o.done = make(chan struct{})

		go func() {
			defer close(o.done)
			o.err = release()
		}()
	})

	select {
	case <-o.done:
		return o.err
	case <-ctx.Done():
	}

	// Both may have been ready, and a release that finished is the better answer.
	select {
	case <-o.done:
		return o.err
	default:
		return errors.Wrap(ctx.Err(), "waiting for shutdown to finish")
	}
}
