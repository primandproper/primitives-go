// Package drain ties a server's lifetime to a context: it serves until the
// context is done, then shuts the server down gracefully within a bound.
//
// It is one function used by both servers because what can be got wrong is the
// same in each: the drain must not inherit the cancellation that started it,
// and Serve must not return while requests are still finishing, or a caller
// that exits when Serve does cuts them off.
package drain

import (
	"context"
	"time"

	"github.com/primandproper/primitives-go/v3/errors"
)

// Serve runs serve until it returns or ctx is done, whichever is first.
//
// When ctx is done it calls shutdown with a context that expires after timeout
// and keeps ctx's values but not its cancellation, and returns once shutdown
// has. serve must return nil when it was stopped by a shutdown, whoever called
// it.
//
// A shutdown that fails is returned without waiting for serve, because a server
// that could not be drained may not come back from serving either.
func Serve(ctx context.Context, timeout time.Duration, serve func() error, shutdown func(context.Context) error) error {
	served := make(chan error, 1)
	go func() { served <- serve() }()

	select {
	case err := <-served:
		// Serving can end because someone else called shutdown in the same
		// instant ctx was done. Requests may still be in flight then, so the
		// drain is waited for below all the same.
		if err != nil || ctx.Err() == nil {
			return err
		}

		served <- nil
	case <-ctx.Done():
	}

	drainCtx, cancel := context.WithTimeout(context.WithoutCancel(ctx), timeout)
	defer cancel()

	if err := shutdown(drainCtx); err != nil {
		return errors.Wrap(err, "draining after the serving context was done")
	}

	return <-served
}
