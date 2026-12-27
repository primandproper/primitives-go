package sse

import (
	"context"
	"net/http"
	"sync/atomic"
	"time"

	"github.com/primandproper/primitives-go/v3/errors"
	"github.com/primandproper/primitives-go/v3/eventstream"
	essse "github.com/primandproper/primitives-go/v3/eventstream/sse"
	"github.com/primandproper/primitives-go/v3/notifications/async"
	"github.com/primandproper/primitives-go/v3/observability"
	"github.com/primandproper/primitives-go/v3/observability/keys"
)

const (
	o11yName = "async_notifications_sse"

	// closeTimeout bounds how long Close waits for connections to finish closing.
	// A stream's Close gives a client that is behind a moment to catch up before
	// cutting it off.
	closeTimeout = 5 * time.Second
)

var (
	_ async.AsyncNotifier      = (*Notifier)(nil)
	_ async.ConnectionAcceptor = (*Notifier)(nil)

	// ErrNilConfig indicates a nil *Config.
	//
	// SSE has nothing to configure — the Config is empty, and everything this
	// notifier needs arrives as options — so a nil one could be accepted without
	// consequence. It is refused anyway, because the websocket sibling refuses
	// one and a caller wiring both from the same config tree should not have to
	// remember which of the two tolerates a missing block. A Config that later
	// grows a field would turn the tolerated nil into a silent default.
	ErrNilConfig = errors.New("sse async notifier config is nil")
)

// Notifier is an SSE-backed AsyncNotifier that manages direct client connections.
// Note that AcceptConnection blocks the calling goroutine for the lifetime of the
// client connection, as SSE uses the HTTP response writer directly.
type Notifier struct {
	o11y     observability.Observer
	upgrader *essse.Upgrader
	manager  *eventstream.StreamManager[eventstream.EventStream]
	closed   atomic.Bool
}

// NewNotifier creates a new SSE-backed AsyncNotifier.
func NewNotifier(cfg *Config, opts ...Option) (*Notifier, error) {
	if cfg == nil {
		return nil, ErrNilConfig
	}

	o := newOptions(opts)

	return &Notifier{
		o11y:     observability.NewObserver(o11yName, o.logger, o.tracerProvider),
		upgrader: essse.NewUpgrader(essse.WithLogger(o.logger), essse.WithTracerProvider(o.tracerProvider), essse.WithMetricsProvider(o.metricsProvider)),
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

// AcceptConnection upgrades the HTTP connection to an SSE stream and registers it
// under the given channel and memberID. This method blocks the calling goroutine
// until the client disconnects or the notifier is closed.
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
		return op.Error(err, "upgrading SSE connection")
	}

	deregister := n.manager.Add(ctx, channel, memberID, stream)

	// Deregister first, so no new publish picks the stream up, then close it,
	// which waits for a write already in progress. Only after both may this
	// handler return: net/http recycles w's buffer the moment it does, and a write
	// still going to it would be writing into another connection's response.
	defer func(removeCtx context.Context) {
		deregister(removeCtx)
		_ = stream.Close() //nolint:errcheck // an SSE stream's Close cannot fail
	}(ctx)

	// Close may have run since the check above. It sets closed before it empties the
	// manager, so a stream added too late for Close to find is always seen here.
	if n.closed.Load() {
		_ = stream.Close() //nolint:errcheck // the notifier is closed and the client is being dropped
	}

	// Block until the client disconnects or the notifier is closed.
	<-stream.Done()

	return nil
}

// Close closes every connection the notifier holds and refuses new ones. Each blocked
// AcceptConnection returns, so an http.Server waiting on those handlers can shut
// down: close the notifier before, or while, calling http.Server.Shutdown.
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
