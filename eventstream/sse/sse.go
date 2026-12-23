package sse

import (
	"bytes"
	"context"
	"fmt"
	"net/http"
	"strconv"
	"strings"
	"sync"

	"github.com/primandproper/primitives-go/v3/errors"
	"github.com/primandproper/primitives-go/v3/eventstream"
	"github.com/primandproper/primitives-go/v3/observability"
	"github.com/primandproper/primitives-go/v3/observability/keys"
)

const name = "sse_stream"

var (
	_ eventstream.EventStreamUpgrader = (*Upgrader)(nil)
	_ eventstream.EventStream         = (*sseStream)(nil)
)

// Upgrader upgrades HTTP connections to SSE event streams.
type Upgrader struct {
	o11y observability.Observer
	// retryFrame is the "retry:" field every stream opens with, formatted once
	// because it is the same bytes for every stream this Upgrader makes. Empty
	// when no reconnect delay was configured, which is the emit-nothing case.
	retryFrame []byte
}

// NewUpgrader creates a new SSE Upgrader.
func NewUpgrader(opts ...Option) *Upgrader {
	o := newOptions(opts)

	u := &Upgrader{
		o11y: observability.NewObserver(name, o.logger, o.tracerProvider),
	}

	// The zero ReconnectDelay is the absent one: NewReconnectDelay refuses
	// everything below a millisecond, so no delay a caller could have built
	// arrives here as zero.
	if d := o.reconnectDelay.Duration(); d > 0 {
		u.retryFrame = []byte("retry: " + strconv.FormatInt(d.Milliseconds(), 10) + "\n\n")
	}

	return u
}

// UpgradeToEventStream upgrades an HTTP connection to a unidirectional SSE event stream.
//
// The stream writes to w for as long as it is open, so the handler that upgraded
// it must Close it before returning, including when it returns because Done
// fired. Close waits for any Send in progress; without it, a Send can still be
// writing to w after net/http has recycled w's buffer for another connection.
func (u *Upgrader) UpgradeToEventStream(w http.ResponseWriter, r *http.Request) (eventstream.EventStream, error) {
	flusher, ok := w.(http.Flusher)
	if !ok {
		return nil, errors.New("streaming not supported by response writer")
	}

	w.Header().Set("Content-Type", "text/event-stream")
	w.Header().Set("Cache-Control", "no-cache")
	w.Header().Set("Connection", "keep-alive")

	// The reconnection hint goes out with the headers rather than with the first
	// event, because the streams that most need it are the quiet ones: a fleet
	// reconnecting into a proxy that has just restarted has, by definition,
	// received no events yet.
	if len(u.retryFrame) > 0 {
		if _, err := w.Write(u.retryFrame); err != nil {
			return nil, errors.Wrap(err, "writing reconnection time")
		}
	}

	flusher.Flush()

	ctx, cancel := context.WithCancel(r.Context())

	return &sseStream{
		w:       w,
		flusher: flusher,
		cancel:  cancel,
		done:    ctx.Done(),
		o11y:    u.o11y,
	}, nil
}

// errStreamClosed is what Send returns once the stream has been closed, or once
// the request it was upgraded from has ended.
var errStreamClosed = errors.New("stream closed")

// sseStream writes events to the http.ResponseWriter it was upgraded from.
//
// That writer belongs to net/http, which reclaims it the moment the handler
// returns: the buffered writer behind it goes back into a sync.Pool and can be
// handed to another connection. So the handler must Close the stream before it
// returns. Close takes the same lock Send writes under and marks the stream
// closed, which means that once Close has returned no Send is touching the
// writer and none will. A handler that returns on Done without closing leaves a
// Send that was already past its check free to write into another client's
// response.
type sseStream struct {
	o11y    observability.Observer
	w       http.ResponseWriter
	flusher http.Flusher
	cancel  context.CancelFunc
	done    <-chan struct{}
	mu      sync.Mutex
	closed  bool
}

// Send writes an event to the SSE stream in standard SSE format.
func (s *sseStream) Send(ctx context.Context, event *eventstream.Event) error {
	_, op := s.o11y.BeginCustom(ctx, "sse_send")
	defer op.End()

	op.Set("event.type", event.Type).Set(keys.LengthKey, len(event.Payload))

	s.mu.Lock()
	defer s.mu.Unlock()

	// The flag is what makes Close a barrier: it is set under this lock, so a
	// Send that gets here after Close has returned sees it. Done alone is not
	// enough, because the request's context ending tells a Send the client has
	// gone but says nothing about whether the handler has returned.
	if s.closed {
		return errStreamClosed
	}

	select {
	case <-s.done:
		return errStreamClosed
	default:
	}

	if event.Type != "" {
		// Event types are single-line tokens; strip CR/LF so a newline-bearing type
		// can't inject additional SSE fields.
		eventType := strings.NewReplacer("\r", "", "\n", "").Replace(event.Type)
		if _, err := fmt.Fprintf(s.w, "event: %s\n", eventType); err != nil {
			return op.Error(err, "writing event type")
		}
	}

	// Emit the payload as one `data:` line per source line. Splitting on newlines
	// keeps a payload that contains "\n" (or an embedded "event:"/"data:" line) from
	// breaking the SSE framing or injecting control fields. CR and CRLF are
	// normalized to LF first so a lone "\r" can't split a line either.
	normalized := bytes.ReplaceAll(bytes.ReplaceAll(event.Payload, []byte("\r\n"), []byte("\n")), []byte("\r"), []byte("\n"))
	for line := range bytes.SplitSeq(normalized, []byte("\n")) {
		if _, err := fmt.Fprintf(s.w, "data: %s\n", line); err != nil {
			return op.Error(err, "writing event data")
		}
	}
	if _, err := fmt.Fprint(s.w, "\n"); err != nil {
		return op.Error(err, "writing event terminator")
	}

	s.flusher.Flush()

	return nil
}

// Done returns a channel that closes when the stream terminates.
func (s *sseStream) Done() <-chan struct{} {
	return s.done
}

// Close terminates the SSE stream. It waits for a Send already in progress to
// return, and every Send after it returns an error without writing, so once it
// has returned the handler may return and let net/http reclaim the writer.
// Closing more than once is harmless.
func (s *sseStream) Close() error {
	s.mu.Lock()
	defer s.mu.Unlock()

	s.closed = true
	s.cancel()

	return nil
}
