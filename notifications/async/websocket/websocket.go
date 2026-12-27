package websocket

import (
	"context"
	"net/http"
	"sync/atomic"
	"time"

	"github.com/primandproper/primitives-go/v3/errors"
	"github.com/primandproper/primitives-go/v3/eventstream"
	eswebsocket "github.com/primandproper/primitives-go/v3/eventstream/websocket"
	"github.com/primandproper/primitives-go/v3/notifications/async"
	"github.com/primandproper/primitives-go/v3/observability"
	"github.com/primandproper/primitives-go/v3/observability/keys"
)

const (
	o11yName = "async_notifications_websocket"

	// closeTimeout bounds how long Close waits for connections to finish closing.
	// A stream's Close gives a client that is behind a moment to catch up before
	// cutting it off.
	closeTimeout = 5 * time.Second
)

var (
	_ async.AsyncNotifier      = (*Notifier)(nil)
	_ async.ConnectionAcceptor = (*Notifier)(nil)

	ErrNilConfig = errors.New("websocket async notifier config is nil")
)

// Notifier is a WebSocket-backed AsyncNotifier that manages direct client connections.
type Notifier struct {
	o11y     observability.Observer
	upgrader *eswebsocket.Upgrader
	manager  *eventstream.StreamManager[eventstream.EventStream]
	closed   atomic.Bool
}

// NewNotifier creates a new WebSocket-backed AsyncNotifier.
func NewNotifier(cfg *Config, opts ...Option) (*Notifier, error) {
	if cfg == nil {
		return nil, ErrNilConfig
	}

	o := newOptions(opts)

	return &Notifier{
		o11y:     observability.NewObserver(o11yName, o.logger, o.tracerProvider),
		upgrader: eswebsocket.NewUpgrader(cfg.eventStreamConfig(), eswebsocket.WithLogger(o.logger), eswebsocket.WithTracerProvider(o.tracerProvider), eswebsocket.WithMetricsProvider(o.metricsProvider)),
		manager:  eventstream.NewStreamManager[eventstream.EventStream](eventstream.WithTracerProvider(o.tracerProvider), eventstream.WithLogger(o.logger)),
	}, nil
}

// Publish sends an event to all connected clients on the given channel.
//
// It queues the event for each client and does not wait for any of them, so a client
// that has stopped reading delays nobody. One whose queue fills is disconnected, and
// has to reconnect.
//
// One client's failure does not stop the others: every connection on the channel
// is attempted, and the joined per-client failures come back from here, so a
// non-nil error means the event reached a subset of the channel.
func (n *Notifier) Publish(ctx context.Context, channel string, event *async.Event) error {
	ctx, op := n.o11y.Begin(ctx,
		observability.WithValue(keys.ChannelKey, channel),
		observability.WithValue(keys.EventTypeKey, event.Type),
		observability.WithValue(keys.LengthKey, len(event.Data)),
	)
	defer op.End()

	esEvent := &eventstream.Event{
		Type:    event.Type,
		Payload: event.Data,
	}

	if err := n.manager.BroadcastToGroup(ctx, channel, esEvent); err != nil {
		return op.Error(err, "broadcasting event to channel")
	}

	return nil
}

// AcceptConnection upgrades the HTTP connection to a WebSocket and registers it
// under the given channel and memberID.
//
// A member may hold several connections to a channel at once. Once the notifier has
// been closed it returns async.ErrNotifierClosed without writing a response.
func (n *Notifier) AcceptConnection(w http.ResponseWriter, r *http.Request, channel, memberID string) error {
	ctx, op := n.o11y.Begin(r.Context())
	defer op.End()

	op.Set(keys.ChannelKey, channel).Set(keys.MemberIDKey, memberID)

	if n.closed.Load() {
		return op.Error(async.ErrNotifierClosed, "accepting connection")
	}

	stream, err := n.upgrader.UpgradeToEventStream(w, r)
	if err != nil {
		return op.Error(err, "upgrading websocket connection")
	}

	deregister := n.manager.Add(ctx, channel, memberID, stream)

	go func(removeCtx context.Context) {
		<-stream.Done()
		deregister(removeCtx)
	}(ctx)

	// Close may have run since the check above. It sets closed before it empties the
	// manager, so a stream added too late for Close to find is always seen here.
	if n.closed.Load() {
		_ = stream.Close() //nolint:errcheck // the notifier is closed and the client is being dropped
	}

	return nil
}

// Close closes every connection the notifier holds and refuses new ones. Each
// peer is sent a close frame. http.Server.Shutdown does not track these
// connections, so this is the only thing that closes them on a deploy.
//
// It waits up to five seconds for them to finish closing, and returns an error if
// some had not. Closing more than once is harmless.
func (n *Notifier) Close() error {
	return n.Shutdown(context.Background())
}

// Shutdown is Close under the name a do container calls. It waits no
// longer than Close does, and stops sooner if ctx is done sooner.
func (n *Notifier) Shutdown(ctx context.Context) error {
	n.closed.Store(true)

	ctx, cancel := context.WithTimeout(ctx, closeTimeout)
	defer cancel()

	ctx, op := n.o11y.Begin(ctx)
	defer op.End()

	if err := n.manager.CloseAll(ctx); err != nil {
		return op.Error(err, "closing connections")
	}

	return nil
}
