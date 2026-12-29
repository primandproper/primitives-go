package async

import (
	"context"
	"encoding/json"
	"net/http"

	"github.com/primandproper/primitives-go/v3/errors"
)

// ErrNotifierClosed is returned by AcceptConnection once the notifier has been
// closed. Nothing has been written to the response when it is returned, so the
// handler still chooses the status code.
var ErrNotifierClosed = errors.New("async notifier is closed")

// Event represents an async notification event to be published to a channel.
type Event struct {
	Type string          `json:"type"`
	Data json.RawMessage `json:"data,omitempty"`
}

// AsyncNotifier publishes events to named channels.
// Implementations may deliver via WebSocket, SSE, Pusher, Ably, or other backends.
type AsyncNotifier interface {
	// Publish sends an event to all subscribers of the given channel.
	Publish(ctx context.Context, channel string, event *Event) error
	// Close releases resources held by the notifier. For a backend that is also a
	// ConnectionAcceptor, that includes every client connection it holds.
	Close() error
}

// ConnectionAcceptor is an optional interface implemented by backends that
// require server-side HTTP connection management (WebSocket, SSE).
// Callers may type-assert an AsyncNotifier to ConnectionAcceptor when they
// need to accept inbound client connections.
type ConnectionAcceptor interface {
	// AcceptConnection upgrades an HTTP request to a persistent connection
	// and registers it under the given channel and memberID.
	// The connection is managed internally; events published to the channel
	// will be delivered to this connection.
	//
	// A member may hold several connections to a channel at once, and each
	// receives every event. After Close, it returns ErrNotifierClosed.
	AcceptConnection(w http.ResponseWriter, r *http.Request, channel, memberID string) error
}
