package sse

import (
	"bytes"
	"context"
	"net/http"
	"strconv"
	"strings"
	"sync"
	"time"

	"github.com/primandproper/primitives-go/v3/errors"
	"github.com/primandproper/primitives-go/v3/eventstream"
	"github.com/primandproper/primitives-go/v3/eventstream/internal/outbound"
	"github.com/primandproper/primitives-go/v3/observability"
	"github.com/primandproper/primitives-go/v3/observability/keys"
	"github.com/primandproper/primitives-go/v3/observability/metrics"
)

const name = "sse_stream"

var (
	_ eventstream.EventStreamUpgrader = (*Upgrader)(nil)
	_ eventstream.EventStream         = (*sseStream)(nil)
)

// Upgrader upgrades HTTP connections to SSE event streams.
type Upgrader struct {
	o11y      observability.Observer
	overflows metrics.Int64Counter
	// retryFrame is the "retry:" field every stream opens with, formatted once
	// because it is the same bytes for every stream this Upgrader makes. Empty
	// when no reconnect delay was configured, which is the emit-nothing case.
	retryFrame []byte
}

// NewUpgrader creates a new SSE Upgrader.
func NewUpgrader(opts ...Option) *Upgrader {
	o := newOptions(opts)

	o11y := observability.NewObserver(name, o.logger, o.tracerProvider)

	u := &Upgrader{
		o11y:      o11y,
		overflows: outbound.NewOverflowCounter(o.metricsProvider, name, o11y.Logger()),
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
// fired. Close waits for any write in progress; without it, one can still be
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

	return newStream(r.Context(), w, u.o11y, u.overflows), nil
}

// sseStream writes events to the http.ResponseWriter it was upgraded from, through
// a queue whose goroutine does the writing.
//
// That writer belongs to net/http, which reclaims it the moment the handler
// returns: the buffered writer behind it goes back into a sync.Pool and can be
// handed to another connection. So the handler must Close the stream before it
// returns. Close waits for the queue's goroutine to finish, which means that once
// it has returned nothing is touching the writer and nothing will. A handler that
// returns on Done without closing leaves a write already in progress free to land
// in another client's response.
type sseStream struct {
	o11y  observability.Observer
	queue *outbound.Queue
}

func newStream(ctx context.Context, w http.ResponseWriter, o11y observability.Observer, overflows metrics.Int64Counter) *sseStream {
	s := &sseStream{
		o11y:  o11y,
		queue: outbound.New(&responseSink{w: w, controller: http.NewResponseController(w)}, o11y.Logger(), overflows),
	}

	// The request ending is how a client's departure is noticed.
	context.AfterFunc(ctx, s.queue.Abandon)

	return s
}

// Send queues an event for the client, encoded in standard SSE format. It does not
// wait for the client to take it.
func (s *sseStream) Send(ctx context.Context, event *eventstream.Event) error {
	_, op := s.o11y.BeginCustom(ctx, "sse_send")
	defer op.End()

	op.Set("event.type", event.Type).Set(keys.LengthKey, len(event.Payload))

	if err := s.queue.Send(ctx, encode(event)); err != nil {
		return op.Error(err, "queueing event")
	}

	return nil
}

// Done returns a channel that closes when the stream terminates.
func (s *sseStream) Done() <-chan struct{} {
	return s.queue.Done()
}

// Close terminates the SSE stream. It gives the client a moment to take what is
// already queued and waits for the write in progress to end, and every Send after it
// returns an error without writing, so once it has returned the handler may return
// and let net/http reclaim the writer. Closing more than once is harmless.
func (s *sseStream) Close() error {
	s.queue.Close()

	return nil
}

// encode renders an event as one SSE frame.
func encode(event *eventstream.Event) []byte {
	var frame bytes.Buffer

	if event.Type != "" {
		// Event types are single-line tokens; strip CR/LF so a newline-bearing type
		// can't inject additional SSE fields.
		frame.WriteString("event: ")
		frame.WriteString(strings.NewReplacer("\r", "", "\n", "").Replace(event.Type))
		frame.WriteByte('\n')
	}

	// Emit the payload as one `data:` line per source line. Splitting on newlines
	// keeps a payload that contains "\n" (or an embedded "event:"/"data:" line) from
	// breaking the SSE framing or injecting control fields. CR and CRLF are
	// normalized to LF first so a lone "\r" can't split a line either.
	normalized := bytes.ReplaceAll(bytes.ReplaceAll(event.Payload, []byte("\r\n"), []byte("\n")), []byte("\r"), []byte("\n"))
	for line := range bytes.SplitSeq(normalized, []byte("\n")) {
		frame.WriteString("data: ")
		frame.Write(line)
		frame.WriteByte('\n')
	}

	frame.WriteByte('\n')

	return frame.Bytes()
}

// responseSink writes frames to an http.ResponseWriter under a write deadline.
//
// A writer wrapped by middleware that hides the connection's deadlines, by not
// implementing Unwrap, is written to without one.
type responseSink struct {
	w          http.ResponseWriter
	controller *http.ResponseController
	mu         sync.Mutex
	// interrupted keeps a write that is just starting from replacing the deadline
	// Interrupt set.
	interrupted bool
}

func (s *responseSink) Write(frame []byte) error {
	s.setDeadline(time.Now().Add(outbound.WriteWait))
	// Cleared again because HTTP/2 resets a stream when its deadline passes, whether
	// or not anything is being written.
	defer s.setDeadline(time.Time{})

	if _, err := s.w.Write(frame); err != nil {
		return errors.Wrap(err, "writing event")
	}

	return errors.Wrap(s.controller.Flush(), "flushing event")
}

func (s *responseSink) Interrupt() {
	s.mu.Lock()
	defer s.mu.Unlock()

	s.interrupted = true
	// A time in the past fails the write in progress.
	_ = s.controller.SetWriteDeadline(time.Unix(1, 0)) //nolint:errcheck // unsupported by this writer, so there is nothing to interrupt it with
}

func (s *responseSink) setDeadline(deadline time.Time) {
	s.mu.Lock()
	defer s.mu.Unlock()

	if !s.interrupted {
		_ = s.controller.SetWriteDeadline(deadline) //nolint:errcheck // best-effort: a writer without deadlines is still writable
	}
}
