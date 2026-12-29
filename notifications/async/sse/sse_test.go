package sse

import (
	"bufio"
	"context"
	"encoding/json"
	"errors"
	"io"
	"net/http"
	"net/http/httptest"
	"strings"
	"testing"
	"time"

	"github.com/primandproper/primitives-go/v3/eventstream"
	"github.com/primandproper/primitives-go/v3/notifications/async"
	"github.com/primandproper/primitives-go/v3/observability"
	"github.com/primandproper/primitives-go/v3/observability/keys"

	"github.com/shoenig/test"
	"github.com/shoenig/test/must"
)

// newRecordingNotifier builds a Notifier with a RecordingObserver swapped in, so a
// test can both drive a method and assert which operations it observed.
func newRecordingNotifier(t *testing.T) (*Notifier, *observability.RecordingObserver) {
	t.Helper()

	n, err := NewNotifier(&Config{})
	must.NoError(t, err)
	must.NotNil(t, n)

	obs := observability.NewRecordingObserver()
	n.o11y = obs

	return n, obs
}

// nonFlushingResponseWriter is an http.ResponseWriter that deliberately does not
// implement http.Flusher, so the SSE upgrade fails.
type nonFlushingResponseWriter struct {
	header http.Header
}

func (w *nonFlushingResponseWriter) Header() http.Header {
	if w.header == nil {
		w.header = http.Header{}
	}
	return w.header
}

func (w *nonFlushingResponseWriter) Write(b []byte) (int, error) { return len(b), nil }

func (w *nonFlushingResponseWriter) WriteHeader(int) {}

var errStub = errors.New("stub error")

// failingStream is an eventstream.EventStream whose Send always fails, standing
// in for a client the notifier can no longer reach.
type failingStream struct{}

func (*failingStream) Send(context.Context, *eventstream.Event) error { return errStub }
func (*failingStream) Done() <-chan struct{}                          { return make(chan struct{}) }
func (*failingStream) Close() error                                   { return nil }

func TestNewNotifier(T *testing.T) {
	T.Parallel()

	T.Run("standard", func(t *testing.T) {
		t.Parallel()

		n, err := NewNotifier(&Config{})
		must.NoError(t, err)
		must.NotNil(t, n)
	})

	T.Run("nil config", func(t *testing.T) {
		t.Parallel()

		n, err := NewNotifier(nil)
		must.ErrorIs(t, err, ErrNilConfig)
		must.Nil(t, n)
	})
}

func TestNotifier_Publish(T *testing.T) {
	T.Parallel()

	T.Run("propagates a client's send failure", func(t *testing.T) {
		t.Parallel()

		ctx := t.Context()

		n, obs := newRecordingNotifier(t)
		n.manager.Add(ctx, "test-channel", "member-1", &failingStream{})

		event := &async.Event{
			Type: "test",
			Data: json.RawMessage(`{"key":"value"}`),
		}

		err := n.Publish(ctx, "test-channel", event)

		// A publish that reached nobody is no longer reported as a success: the
		// broadcast's joined per-client failures come back from Publish.
		must.ErrorIs(t, err, errStub)

		must.SliceLen(t, 1, obs.Operations)
		op := obs.ObservedOperationWithData(t, map[string]any{
			keys.ChannelKey:   "test-channel",
			keys.EventTypeKey: event.Type,
			keys.LengthKey:    len(event.Data),
		})
		test.True(t, op.Ended)
		must.SliceLen(t, 1, op.Errors)
	})

	T.Run("no connected clients", func(t *testing.T) {
		t.Parallel()

		n, obs := newRecordingNotifier(t)

		event := &async.Event{
			Type: "test",
			Data: json.RawMessage(`{"key":"value"}`),
		}

		err := n.Publish(context.Background(), "test-channel", event)
		test.NoError(t, err)

		// Publish observes the channel, event type, and payload length.
		must.SliceLen(t, 1, obs.Operations)
		op := obs.ObservedOperationWithData(t, map[string]any{
			keys.ChannelKey:   "test-channel",
			keys.EventTypeKey: event.Type,
			keys.LengthKey:    len(event.Data),
		})
		test.True(t, op.Ended)
	})

	T.Run("with connected client", func(t *testing.T) {
		t.Parallel()

		n, err := NewNotifier(&Config{})
		must.NoError(t, err)

		ready := make(chan struct{})
		server := httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
			close(ready)
			acceptErr := n.AcceptConnection(w, r, "test-channel", "member-1")
			test.NoError(t, acceptErr)
		}))
		defer server.Close()

		req, err := http.NewRequestWithContext(t.Context(), http.MethodGet, server.URL, http.NoBody)
		must.NoError(t, err)

		resp, err := http.DefaultClient.Do(req)
		must.NoError(t, err)
		defer resp.Body.Close()

		<-ready
		// give the connection time to register
		time.Sleep(50 * time.Millisecond)

		err = n.Publish(context.Background(), "test-channel", &async.Event{
			Type: "greeting",
			Data: json.RawMessage(`{"hello":"world"}`),
		})
		test.NoError(t, err)

		scanner := bufio.NewScanner(resp.Body)
		var eventLine, dataLine string
		for scanner.Scan() {
			line := scanner.Text()
			if strings.HasPrefix(line, "event:") {
				eventLine = line
			}
			if strings.HasPrefix(line, "data:") {
				dataLine = line
				break
			}
		}

		test.StrContains(t, eventLine, "greeting")
		test.StrContains(t, dataLine, `{"hello":"world"}`)
	})
}

func TestNotifier_AcceptConnection(T *testing.T) {
	T.Parallel()

	T.Run("with failing upgrade", func(t *testing.T) {
		t.Parallel()

		n, obs := newRecordingNotifier(t)

		req, err := http.NewRequestWithContext(t.Context(), http.MethodGet, "http://example.com", http.NoBody)
		must.NoError(t, err)

		// A ResponseWriter that does not implement http.Flusher fails the upgrade.
		err = n.AcceptConnection(&nonFlushingResponseWriter{}, req, "test-channel", "member-1")
		must.Error(t, err)

		// The channel and member are observed before the upgrade is attempted,
		// and the failure must still be recorded on an ended operation.
		must.SliceLen(t, 1, obs.Operations)
		op := obs.ObservedOperationWithData(t, map[string]any{
			keys.ChannelKey:  "test-channel",
			keys.MemberIDKey: "member-1",
		})
		test.True(t, op.Ended)
		must.SliceLen(t, 1, op.Errors)
	})

	// A client disconnecting while a publish is mid-Send used to let the handler
	// return, and net/http recycle the response's buffered writer, while Send was
	// still writing to it: a data race under -race, and a nil dereference in
	// bufio.(*Writer).Flush without it. AcceptConnection now closes the stream
	// before returning, which waits out a write in progress, so a publisher running
	// flat out against clients that keep reconnecting has nothing to race.
	T.Run("does not return while a publish is still writing", func(t *testing.T) {
		t.Parallel()

		n, err := NewNotifier(&Config{})
		must.NoError(t, err)

		// Every connection shares a member ID, so each one is a reconnect racing
		// its predecessor's cleanup.
		server := httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
			_ = n.AcceptConnection(w, r, "test-channel", "member-1")
		}))
		defer server.Close()

		stop := make(chan struct{})
		publisherDone := make(chan struct{})
		go func() {
			defer close(publisherDone)

			event := &async.Event{Type: "tick", Data: json.RawMessage(`{"a":1}`)}
			for {
				select {
				case <-stop:
					return
				default:
					_ = n.Publish(context.Background(), "test-channel", event)
				}
			}
		}()

		for range 200 {
			// The timeout only bounds a client that never sees an event: it gives
			// up and the loop moves on, rather than hanging the run.
			ctx, cancel := context.WithTimeout(t.Context(), 5*time.Second)

			req, reqErr := http.NewRequestWithContext(ctx, http.MethodGet, server.URL, http.NoBody)
			must.NoError(t, reqErr)

			resp, doErr := http.DefaultClient.Do(req)
			if doErr == nil {
				// Read until the first event lands, so the stream is registered and
				// being written to when the client goes away.
				_, _ = resp.Body.Read(make([]byte, 64))
				cancel()
				_ = resp.Body.Close()
			} else {
				cancel()
			}
		}

		close(stop)
		<-publisherDone
	})
}

func TestNotifier_Close(T *testing.T) {
	T.Parallel()

	T.Run("standard", func(t *testing.T) {
		t.Parallel()

		n, err := NewNotifier(&Config{})
		must.NoError(t, err)

		test.NoError(t, n.Close())
	})
}

// connect opens an SSE connection and returns once the notifier has it registered.
func connect(t *testing.T, n *Notifier, url string, want int) *http.Response {
	t.Helper()

	req, err := http.NewRequestWithContext(t.Context(), http.MethodGet, url, http.NoBody)
	must.NoError(t, err)

	resp, err := http.DefaultClient.Do(req)
	must.NoError(t, err)
	t.Cleanup(func() { _ = resp.Body.Close() })

	waitForStreams(t, n, want)

	return resp
}

func waitForStreams(t *testing.T, n *Notifier, want int) {
	t.Helper()

	deadline := time.Now().Add(5 * time.Second)
	for n.manager.GetStreamCount(t.Context(), "test-channel") != want {
		if time.Now().After(deadline) {
			t.Fatalf("never reached %d registered streams", want)
		}
		time.Sleep(time.Millisecond)
	}
}

func TestNotifier_multipleConnectionsPerMember(T *testing.T) {
	T.Parallel()

	T.Run("closing one leaves the other receiving", func(t *testing.T) {
		t.Parallel()

		n, err := NewNotifier(&Config{})
		must.NoError(t, err)

		server := httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
			test.NoError(t, n.AcceptConnection(w, r, "test-channel", "member-1"))
		}))
		t.Cleanup(server.Close)
		t.Cleanup(func() { _ = n.Close() })

		first := connect(t, n, server.URL, 1)
		second := connect(t, n, server.URL, 2)
		secondReader := bufio.NewReader(second.Body)

		must.NoError(t, n.Publish(t.Context(), "test-channel", &async.Event{Type: "one"}))
		line, err := bufio.NewReader(first.Body).ReadString('\n')
		must.NoError(t, err)
		test.EqOp(t, "event: one\n", line)
		line, err = secondReader.ReadString('\n')
		must.NoError(t, err)
		test.EqOp(t, "event: one\n", line)

		must.NoError(t, first.Body.Close())
		waitForStreams(t, n, 1)

		must.NoError(t, n.Publish(t.Context(), "test-channel", &async.Event{Type: "two"}))
		for line != "event: two\n" {
			line, err = secondReader.ReadString('\n')
			must.NoError(t, err)
		}
	})
}

func TestNotifier_Close_openConnections(T *testing.T) {
	T.Parallel()

	T.Run("handlers return and the server shuts down promptly", func(t *testing.T) {
		t.Parallel()

		n, err := NewNotifier(&Config{})
		must.NoError(t, err)

		server := httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
			test.NoError(t, n.AcceptConnection(w, r, "test-channel", "member-1"))
		}))
		t.Cleanup(server.Close)

		first := connect(t, n, server.URL, 1)
		second := connect(t, n, server.URL, 2)

		must.NoError(t, n.Close())
		test.EqOp(t, 0, n.manager.GetStreamCount(t.Context(), "test-channel"))

		ctx, cancel := context.WithTimeout(t.Context(), 5*time.Second)
		defer cancel()
		must.NoError(t, server.Config.Shutdown(ctx))

		// Both response bodies ended cleanly rather than being cut off.
		for _, resp := range []*http.Response{first, second} {
			_, err = io.ReadAll(resp.Body)
			test.NoError(t, err)
		}

		test.NoError(t, n.Close())
	})

	T.Run("refuses connections afterwards without writing a response", func(t *testing.T) {
		t.Parallel()

		n, _ := newRecordingNotifier(t)
		must.NoError(t, n.Close())

		rec := httptest.NewRecorder()
		req := httptest.NewRequestWithContext(t.Context(), http.MethodGet, "/", http.NoBody)

		test.ErrorIs(t, n.AcceptConnection(rec, req, "test-channel", "member-1"), async.ErrNotifierClosed)
		test.False(t, rec.Flushed)
		test.MapEmpty(t, rec.Header())
	})

	T.Run("a connection still upgrading when Close runs is closed too", func(t *testing.T) {
		t.Parallel()

		n, _ := newRecordingNotifier(t)
		req := httptest.NewRequestWithContext(t.Context(), http.MethodGet, "/", http.NoBody)

		// Flush is the last thing the upgrade does before the stream is registered,
		// so closing there lands between AcceptConnection's check and its Add.
		w := &flushHookWriter{ResponseRecorder: httptest.NewRecorder(), onFlush: func() {
			test.NoError(t, n.Close())
		}}

		returned := make(chan error, 1)
		go func() { returned <- n.AcceptConnection(w, req, "test-channel", "member-1") }()

		select {
		case err := <-returned:
			test.NoError(t, err)
		case <-time.After(5 * time.Second):
			t.Fatal("AcceptConnection is still blocked on a closed notifier")
		}
		test.EqOp(t, 0, n.manager.GetStreamCount(t.Context(), "test-channel"))
	})
}

// flushHookWriter runs onFlush in place of flushing.
type flushHookWriter struct {
	*httptest.ResponseRecorder
	onFlush func()
}

func (w *flushHookWriter) Flush() { w.onFlush() }

func TestNotifier_stalledClient(T *testing.T) {
	T.Parallel()

	for _, protocol := range []string{"HTTP/1.1", "HTTP/2.0"} {
		T.Run("does not delay the others, and is disconnected, over "+protocol, func(t *testing.T) {
			t.Parallel()

			n, err := NewNotifier(&Config{})
			must.NoError(t, err)

			server := httptest.NewUnstartedServer(http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
				test.EqOp(t, protocol, r.Proto)
				_ = n.AcceptConnection(w, r, "test-channel", "member-1")
			}))
			server.EnableHTTP2 = protocol == "HTTP/2.0"
			server.StartTLS()
			t.Cleanup(server.Close)
			t.Cleanup(func() { _ = n.Close() })

			open := func(want int) *http.Response {
				req, reqErr := http.NewRequestWithContext(t.Context(), http.MethodGet, server.URL, http.NoBody)
				must.NoError(t, reqErr)

				resp, doErr := server.Client().Do(req)
				must.NoError(t, doErr)
				t.Cleanup(func() { _ = resp.Body.Close() })
				waitForStreams(t, n, want)

				return resp
			}

			// Never read from.
			open(1)
			reader := bufio.NewReader(open(2).Body)

			event := &async.Event{Type: "big", Data: json.RawMessage(`"` + strings.Repeat("x", 16<<10) + `"`)}

			var overflow error
			for range 2000 {
				start := time.Now()
				publishErr := n.Publish(t.Context(), "test-channel", event)
				test.Less(t, 2*time.Second, time.Since(start))

				// The type, data and blank lines of one event.
				for range 3 {
					_, readErr := reader.ReadString('\n')
					must.NoError(t, readErr)
				}

				if publishErr != nil {
					overflow = publishErr

					break
				}
			}

			must.ErrorIs(t, overflow, eventstream.ErrSendQueueFull)
			waitForStreams(t, n, 1)
		})
	}
}
