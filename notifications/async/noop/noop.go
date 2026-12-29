// Package noop is the async.AsyncNotifier that publishes to nobody. Publish
// accepts every event on every channel and returns nil: no connected client
// receives it, and no hosted broker is called.
//
// It differs from the sse and websocket providers in kind rather than in
// degree. Those deliver to the clients connected to this replica and miss the
// clients connected elsewhere; this one misses all of them, by design and
// identically at any replica count. Reach for it where a service emits events
// no deployment currently consumes, or in tests that exercise the publish path
// without standing up a transport.
//
// notifications/async/config builds it for the "noop" provider name.
package noop

import (
	"context"

	"github.com/primandproper/primitives-go/v3/notifications/async"
)

var _ async.AsyncNotifier = (*AsyncNotifier)(nil)

// AsyncNotifier is the async.AsyncNotifier that publishes to nobody: Publish
// accepts every event and returns nil.
type AsyncNotifier struct{}

// NewAsyncNotifier returns a new no-op AsyncNotifier.
func NewAsyncNotifier() *AsyncNotifier {
	return &AsyncNotifier{}
}

// Publish is a no-op.
func (*AsyncNotifier) Publish(context.Context, string, *async.Event) error {
	return nil
}

// Close is a no-op.
func (*AsyncNotifier) Close() error {
	return nil
}

// Shutdown is Close under the name a do container calls.
func (a *AsyncNotifier) Shutdown(context.Context) error {
	return a.Close()
}
