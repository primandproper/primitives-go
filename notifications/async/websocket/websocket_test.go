package websocket

import (
	"bufio"
	"context"
	"encoding/json"
	"errors"
	"net"
	"net/http"
	"net/http/httptest"
	"strings"
	"testing"
	"time"

	"github.com/primandproper/primitives-go/v3/eventstream"
	"github.com/primandproper/primitives-go/v3/notifications/async"
	"github.com/primandproper/primitives-go/v3/observability"
	"github.com/primandproper/primitives-go/v3/observability/keys"

	gorillawebsocket "github.com/gorilla/websocket"
	"github.com/shoenig/test"
	"github.com/shoenig/test/must"
)

// newRecordingNotifier builds a Notifier with a RecordingObserver swapped in, so a
// test can both drive the notifier and assert which operations it observed.
func newRecordingNotifier(t *testing.T) (*Notifier, *observability.RecordingObserver) {
	t.Helper()

	n, err := NewNotifier(&Config{})
	must.NoError(t, err)
	must.NotNil(t, n)

	obs := observability.NewRecordingObserver()
	n.o11y = obs

	return n, obs
}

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
		test.Error(t, err)
		test.Nil(t, n)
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

		err := n.Publish(context.Background(), "test-channel", &async.Event{
			Type: "test",
			Data: json.RawMessage(`{"key":"value"}`),
		})
		test.NoError(t, err)

		obs.ObservedOperationWithData(t, map[string]any{})
	})

	T.Run("with connected client", func(t *testing.T) {
		t.Parallel()

		n, err := NewNotifier(&Config{})
		must.NoError(t, err)

		server := httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
			acceptErr := n.AcceptConnection(w, r, "test-channel", "member-1")
			test.NoError(t, acceptErr)
			// keep the handler alive so the websocket stays open
			<-r.Context().Done()
		}))
		defer server.Close()

		wsURL := "ws" + strings.TrimPrefix(server.URL, "http")
		conn, _, err := gorillawebsocket.DefaultDialer.Dial(wsURL, nil)
		must.NoError(t, err)
		defer conn.Close()

		// give the connection time to register
		time.Sleep(50 * time.Millisecond)

		err = n.Publish(context.Background(), "test-channel", &async.Event{
			Type: "greeting",
			Data: json.RawMessage(`{"hello":"world"}`),
		})
		test.NoError(t, err)

		var received map[string]json.RawMessage
		err = conn.ReadJSON(&received)
		must.NoError(t, err)
		test.Eq(t, json.RawMessage(`"greeting"`), received["type"])
	})
}

func TestNotifier_AcceptConnection(T *testing.T) {
	T.Parallel()

	T.Run("standard", func(t *testing.T) {
		t.Parallel()

		n, err := NewNotifier(&Config{})
		must.NoError(t, err)

		server := httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
			acceptErr := n.AcceptConnection(w, r, "channel", "member")
			test.NoError(t, acceptErr)
			<-r.Context().Done()
		}))
		defer server.Close()

		wsURL := "ws" + strings.TrimPrefix(server.URL, "http")
		conn, _, err := gorillawebsocket.DefaultDialer.Dial(wsURL, nil)
		must.NoError(t, err)
		defer conn.Close()
	})

	T.Run("with upgrade failure", func(t *testing.T) {
		t.Parallel()

		n, obs := newRecordingNotifier(t)

		// A plain (non-websocket) request cannot be upgraded, so AcceptConnection
		// returns an error and records it on the operation.
		rec := httptest.NewRecorder()
		req := httptest.NewRequestWithContext(t.Context(), http.MethodGet, "/", http.NoBody)

		err := n.AcceptConnection(rec, req, "channel", "member")
		test.Error(t, err)

		op := obs.ObservedOperationWithData(t, map[string]any{})
		must.SliceLen(t, 1, op.Errors)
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

// connect opens a WebSocket and returns once the notifier has it registered.
func connect(t *testing.T, n *Notifier, serverURL string, want int) *gorillawebsocket.Conn {
	t.Helper()

	conn, resp, err := gorillawebsocket.DefaultDialer.Dial("ws"+strings.TrimPrefix(serverURL, "http"), nil)
	must.NoError(t, err)
	_ = resp.Body.Close()
	t.Cleanup(func() { _ = conn.Close() })
	must.NoError(t, conn.SetReadDeadline(time.Now().Add(5*time.Second)))

	waitForStreams(t, n, want)

	return conn
}

func TestNotifier_openConnections(T *testing.T) {
	T.Parallel()

	setup := func(t *testing.T) (*Notifier, *httptest.Server) {
		t.Helper()

		n, err := NewNotifier(&Config{})
		must.NoError(t, err)

		server := httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
			test.NoError(t, n.AcceptConnection(w, r, "test-channel", "member-1"))
		}))
		t.Cleanup(server.Close)
		t.Cleanup(func() { _ = n.Close() })

		return n, server
	}

	T.Run("closing one of a member's connections leaves the other receiving", func(t *testing.T) {
		t.Parallel()

		n, server := setup(t)
		first := connect(t, n, server.URL, 1)
		second := connect(t, n, server.URL, 2)

		var received eventstream.Event

		must.NoError(t, n.Publish(t.Context(), "test-channel", &async.Event{Type: "one"}))
		must.NoError(t, first.ReadJSON(&received))
		test.EqOp(t, "one", received.Type)
		must.NoError(t, second.ReadJSON(&received))
		test.EqOp(t, "one", received.Type)

		must.NoError(t, first.Close())
		waitForStreams(t, n, 1)

		must.NoError(t, n.Publish(t.Context(), "test-channel", &async.Event{Type: "two"}))
		must.NoError(t, second.ReadJSON(&received))
		test.EqOp(t, "two", received.Type)
	})

	T.Run("Close sends every peer a close frame and empties the manager", func(t *testing.T) {
		t.Parallel()

		n, server := setup(t)
		first := connect(t, n, server.URL, 1)
		second := connect(t, n, server.URL, 2)

		must.NoError(t, n.Close())
		test.EqOp(t, 0, n.manager.GetStreamCount(t.Context(), "test-channel"))

		for _, conn := range []*gorillawebsocket.Conn{first, second} {
			_, _, err := conn.ReadMessage()
			test.True(t, gorillawebsocket.IsCloseError(err, gorillawebsocket.CloseGoingAway), test.Sprintf("got %v", err))
		}

		test.NoError(t, n.Close())
	})

	T.Run("refuses connections once closed", func(t *testing.T) {
		t.Parallel()

		n, _ := newRecordingNotifier(t)
		must.NoError(t, n.Close())

		rec := httptest.NewRecorder()
		req := httptest.NewRequestWithContext(t.Context(), http.MethodGet, "/", http.NoBody)

		test.ErrorIs(t, n.AcceptConnection(rec, req, "test-channel", "member-1"), async.ErrNotifierClosed)
		test.EqOp(t, 0, rec.Body.Len())
	})

	T.Run("a connection still upgrading when Close runs is closed too", func(t *testing.T) {
		t.Parallel()

		n, err := NewNotifier(&Config{})
		must.NoError(t, err)

		// Hijacking happens inside the upgrade, so closing there lands between
		// AcceptConnection's check and its Add.
		server := httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
			hooked := &hijackHookWriter{ResponseWriter: w, onHijack: func() { test.NoError(t, n.Close()) }}
			test.NoError(t, n.AcceptConnection(hooked, r, "test-channel", "member-1"))
		}))
		t.Cleanup(server.Close)

		conn, resp, err := gorillawebsocket.DefaultDialer.Dial("ws"+strings.TrimPrefix(server.URL, "http"), nil)
		must.NoError(t, err)
		_ = resp.Body.Close()
		defer conn.Close()
		must.NoError(t, conn.SetReadDeadline(time.Now().Add(5*time.Second)))

		_, _, err = conn.ReadMessage()
		test.True(t, gorillawebsocket.IsCloseError(err, gorillawebsocket.CloseGoingAway), test.Sprintf("got %v", err))
		waitForStreams(t, n, 0)
	})
}

// hijackHookWriter runs onHijack before hijacking the connection.
type hijackHookWriter struct {
	http.ResponseWriter
	onHijack func()
}

func (w *hijackHookWriter) Hijack() (net.Conn, *bufio.ReadWriter, error) {
	w.onHijack()

	return http.NewResponseController(w.ResponseWriter).Hijack()
}
