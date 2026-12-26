package websocket

import (
	"context"
	"encoding/json"
	"net"
	"net/http"
	"sync"
	"time"

	"github.com/primandproper/primitives-go/v3/errors"
	"github.com/primandproper/primitives-go/v3/eventstream"
	"github.com/primandproper/primitives-go/v3/eventstream/internal/outbound"
	"github.com/primandproper/primitives-go/v3/observability"
	"github.com/primandproper/primitives-go/v3/observability/metrics"

	gorillawebsocket "github.com/gorilla/websocket"
)

var (
	_ eventstream.EventStreamUpgrader              = (*Upgrader)(nil)
	_ eventstream.BidirectionalEventStreamUpgrader = (*Upgrader)(nil)
	_ eventstream.EventStream                      = (*wsStream)(nil)
	_ eventstream.BidirectionalEventStream         = (*bidirectionalWSStream)(nil)
)

const (
	name = "websocket_stream"

	incomingChannelBuffer = 64
	// closeFrameWait is shorter than outbound.WriteWait because the connection is being torn
	// down either way: a peer that cannot take a few bytes promptly is not worth
	// holding a shutdown for.
	closeFrameWait = time.Second
)

// Upgrader upgrades HTTP connections to WebSocket event streams.
type Upgrader struct {
	o11y              observability.Observer
	overflows         metrics.Int64Counter
	wsUpgrader        gorillawebsocket.Upgrader
	heartbeatInterval time.Duration
	maxMessageBytes   int64
}

// NewUpgrader creates a new WebSocket Upgrader. A nil config takes every default.
//
// It does not validate cfg. A negative HeartbeatInterval disables the heartbeat, and
// a negative MaxMessageBytes gets the default limit rather than none.
func NewUpgrader(cfg *Config, opts ...Option) *Upgrader {
	o := newOptions(opts)

	if cfg == nil {
		cfg = &Config{}
	}

	resolved := cfg.WithDefaults()
	o11y := observability.NewObserver(name, o.logger, o.tracerProvider)

	return &Upgrader{
		o11y:      o11y,
		overflows: outbound.NewOverflowCounter(o.metricsProvider, name, o11y.Logger()),
		wsUpgrader: gorillawebsocket.Upgrader{
			ReadBufferSize:  resolved.ReadBufferSize,
			WriteBufferSize: resolved.WriteBufferSize,
			CheckOrigin:     originChecker(resolved.AllowedOrigins),
		},
		heartbeatInterval: resolved.HeartbeatInterval.Duration(),
		maxMessageBytes:   resolved.MaxMessageBytes,
	}
}

// readLimit is the configured message limit, or fallback when there is none. The
// WebSocket library reads zero and below as unlimited, so neither may reach it.
func (u *Upgrader) readLimit(fallback int64) int64 {
	if u.maxMessageBytes > 0 {
		return u.maxMessageBytes
	}

	return fallback
}

// originChecker builds a CheckOrigin function. With no allowed origins configured
// it returns nil, so gorilla applies its default same-origin policy; otherwise it
// permits only the exact Origin header values in the allowlist (plus originless,
// non-browser clients).
func originChecker(allowedOrigins []string) func(*http.Request) bool {
	if len(allowedOrigins) == 0 {
		return nil
	}

	allowed := make(map[string]struct{}, len(allowedOrigins))
	for _, o := range allowedOrigins {
		allowed[o] = struct{}{}
	}

	return func(r *http.Request) bool {
		origin := r.Header.Get("Origin")
		if origin == "" {
			return true
		}
		_, ok := allowed[origin]
		return ok
	}
}

// UpgradeToEventStream upgrades an HTTP connection to a unidirectional WebSocket event stream.
func (u *Upgrader) UpgradeToEventStream(w http.ResponseWriter, r *http.Request) (eventstream.EventStream, error) {
	conn, err := u.wsUpgrader.Upgrade(w, r, nil)
	if err != nil {
		u.o11y.Logger().Error("upgrading to websocket", err)
		return nil, errors.Wrap(err, "upgrading to websocket")
	}

	conn.SetReadLimit(u.readLimit(DefaultSendOnlyMaxMessageBytes))

	return newWSStream(conn, u.heartbeatInterval, u.o11y, u.overflows), nil
}

// UpgradeToBidirectionalStream upgrades an HTTP connection to a bidirectional WebSocket event stream.
func (u *Upgrader) UpgradeToBidirectionalStream(w http.ResponseWriter, r *http.Request) (eventstream.BidirectionalEventStream, error) {
	conn, err := u.wsUpgrader.Upgrade(w, r, nil)
	if err != nil {
		u.o11y.Logger().Error("upgrading to bidirectional websocket", err)
		return nil, errors.Wrap(err, "upgrading to websocket")
	}

	conn.SetReadLimit(u.readLimit(DefaultBidirectionalMaxMessageBytes))

	return newBidirectionalWSStream(conn, u.heartbeatInterval, u.o11y, u.overflows), nil
}

// wsStream is a unidirectional (send-only) WebSocket event stream.
type wsStream struct {
	o11y              observability.Observer
	conn              *gorillawebsocket.Conn
	queue             *outbound.Queue
	heartbeatInterval *time.Ticker
	closeOnce         func() error
	pongWait          time.Duration
}

func newWSStream(conn *gorillawebsocket.Conn, heartbeat time.Duration, o11y observability.Observer, overflows metrics.Int64Counter) *wsStream {
	s := newWSStreamBase(conn, heartbeat, o11y, overflows)

	// A send-only stream must still read to process control frames (pong/close)
	// and to notice when the client goes away.
	go s.readPump()

	return s
}

// newWSStreamBase builds a wsStream and starts its heartbeat, but leaves reading
// to the caller: the unidirectional stream runs readPump, while the bidirectional
// stream reads in its own readLoop.
func newWSStreamBase(conn *gorillawebsocket.Conn, heartbeat time.Duration, o11y observability.Observer, overflows metrics.Int64Counter) *wsStream {
	s := &wsStream{
		conn:  conn,
		queue: outbound.New(&connSink{conn: conn}, o11y.Logger(), overflows),
		o11y:  o11y,
	}
	s.closeOnce = sync.OnceValue(s.close)

	if heartbeat > 0 {
		s.heartbeatInterval = time.NewTicker(heartbeat)
		s.pongWait = heartbeat + heartbeat/2
		_ = s.conn.SetReadDeadline(time.Now().Add(s.pongWait)) //nolint:errcheck // best-effort; a dead conn surfaces on the next read
		s.conn.SetPongHandler(func(string) error {
			return s.conn.SetReadDeadline(time.Now().Add(s.pongWait))
		})
		go s.heartbeatLoop()
	}

	return s
}

// readPump drains inbound frames so gorilla can process control frames, and
// closes the stream when the client disconnects or the read deadline lapses.
func (s *wsStream) readPump() {
	for {
		if _, _, err := s.conn.ReadMessage(); err != nil {
			if errors.Is(err, gorillawebsocket.ErrReadLimit) ||
				gorillawebsocket.IsUnexpectedCloseError(err, gorillawebsocket.CloseNormalClosure, gorillawebsocket.CloseGoingAway) {
				s.o11y.Logger().Error("reading from websocket", err)
			}
			_ = s.Close() //nolint:errcheck // cleanup on an already-failing connection
			return
		}
	}
}

func (s *wsStream) heartbeatLoop() {
	for {
		select {
		case <-s.queue.Done():
			return
		case <-s.heartbeatInterval.C:
			// WriteControl, unlike WriteMessage, may run alongside the queue's writer.
			err := s.conn.WriteControl(gorillawebsocket.PingMessage, nil, time.Now().Add(outbound.WriteWait))
			if err != nil {
				s.o11y.Logger().Error("sending heartbeat ping", err)
				// The connection is dead. Close the stream so `done` fires and the
				// manager deregisters it, instead of leaving a broken stream registered.
				_ = s.Close() //nolint:errcheck // cleanup on an already-failing connection
				return
			}
		}
	}
}

// Send queues an event for the client, encoded as JSON. It does not wait for the
// client to take it.
func (s *wsStream) Send(ctx context.Context, event *eventstream.Event) error {
	_, op := s.o11y.BeginCustom(ctx, "ws_send")
	defer op.End()

	op.Set("event.type", event.Type)

	frame, err := json.Marshal(event)
	if err != nil {
		return op.Error(err, "encoding event")
	}

	if err = s.queue.Send(ctx, frame); err != nil {
		return op.Error(err, "queueing event")
	}

	return nil
}

// Done returns a channel that closes when the stream terminates.
func (s *wsStream) Done() <-chan struct{} {
	return s.queue.Done()
}

// Close terminates the WebSocket stream. It gives the client a moment to take what
// is already queued, then sends a "going away" (1001) close frame so it can tell a
// deliberate close from a dropped connection. The frame is best-effort, and Close
// does not wait for the peer to answer it. Closing more than once is harmless.
func (s *wsStream) Close() error {
	return s.closeOnce()
}

func (s *wsStream) close() error {
	s.queue.Close()

	if s.heartbeatInterval != nil {
		s.heartbeatInterval.Stop()
	}

	_ = s.conn.WriteControl( //nolint:errcheck // best-effort; the peer may already be gone, or have closed first
		gorillawebsocket.CloseMessage,
		gorillawebsocket.FormatCloseMessage(gorillawebsocket.CloseGoingAway, ""),
		time.Now().Add(closeFrameWait),
	)

	// The queue closes the connection itself when a client stalls or a write fails.
	if err := s.conn.Close(); err != nil && !errors.Is(err, net.ErrClosed) {
		return err
	}

	return nil
}

// connSink writes frames to a WebSocket connection.
type connSink struct {
	conn *gorillawebsocket.Conn
}

func (s *connSink) Write(frame []byte) error {
	_ = s.conn.SetWriteDeadline(time.Now().Add(outbound.WriteWait)) //nolint:errcheck // only records the deadline; WriteMessage surfaces a dead conn

	return s.conn.WriteMessage(gorillawebsocket.TextMessage, frame)
}

// Interrupt closes the connection beneath any TLS rather than the TLS connection
// itself. Closing that one first tries to send the client an alert, which waits up to
// five seconds for a client that has stopped reading.
func (s *connSink) Interrupt() {
	conn := s.conn.NetConn()
	for {
		wrapper, ok := conn.(interface{ NetConn() net.Conn })
		if !ok {
			break
		}

		conn = wrapper.NetConn()
	}

	_ = conn.Close() //nolint:errcheck // closing is what fails the write; there is nothing to do if it was closed already
}

// bidirectionalWSStream extends wsStream with receive capability.
type bidirectionalWSStream struct {
	*wsStream
	incoming chan *eventstream.Event
}

func newBidirectionalWSStream(conn *gorillawebsocket.Conn, heartbeat time.Duration, o11y observability.Observer, overflows metrics.Int64Counter) *bidirectionalWSStream {
	s := &bidirectionalWSStream{
		wsStream: newWSStreamBase(conn, heartbeat, o11y, overflows),
		incoming: make(chan *eventstream.Event, incomingChannelBuffer),
	}

	go s.readLoop()

	return s
}

// readLoop is the bidirectional stream's reader: it delivers inbound events, keeps
// the read deadline fresh, and closes the stream when the client disconnects.
func (s *bidirectionalWSStream) readLoop() {
	defer close(s.incoming)
	defer func() { _ = s.Close() }() //nolint:errcheck // cleanup on stream teardown

	for {
		_, msg, err := s.conn.ReadMessage()
		if err != nil {
			if errors.Is(err, gorillawebsocket.ErrReadLimit) {
				s.o11y.Logger().Error("reading from websocket", err)
			}

			return
		}

		if s.pongWait > 0 {
			_ = s.conn.SetReadDeadline(time.Now().Add(s.pongWait)) //nolint:errcheck // best-effort; the next ReadMessage surfaces a dead conn
		}

		var event eventstream.Event
		if err = json.Unmarshal(msg, &event); err != nil {
			// Logged rather than dropped in silence. A client sending malformed
			// frames otherwise looks, from the server, exactly like a client
			// sending nothing at all — and the frames are discarded either way, so
			// this line is the only evidence that any arrived.
			s.o11y.Logger().Error("discarding malformed inbound websocket event", err)

			continue
		}

		select {
		case s.incoming <- &event:
		case <-s.queue.Done():
			return
		}
	}
}

// Receive returns a channel of inbound events from the client.
func (s *bidirectionalWSStream) Receive() <-chan *eventstream.Event {
	return s.incoming
}
