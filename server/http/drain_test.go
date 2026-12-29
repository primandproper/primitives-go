package http

import (
	"context"
	"io"
	"net/http"
	"testing"
	"time"

	"github.com/primandproper/primitives-go/v3/config"

	"github.com/shoenig/test"
	"github.com/shoenig/test/must"
)

// waitLimit is how long these tests wait for something that should already be
// happening. It is far below DefaultShutdownTimeout, so a drain that ran to the
// default would fail them.
const waitLimit = 10 * time.Second

func receive[T any](t *testing.T, ch <-chan T, what string) T {
	t.Helper()

	select {
	case v := <-ch:
		return v
	case <-time.After(waitLimit):
		t.Fatalf("timed out waiting for %s", what)
		panic("unreachable")
	}
}

type clientResult struct {
	err  error
	body string
}

// inFlight is a served server with one request inside its handler.
type inFlight struct {
	srv     *APIServer
	cancel  context.CancelFunc
	release chan struct{}
	// canceled is closed when the handler's own context is.
	canceled chan struct{}
	served   chan error
	result   chan clientResult
}

// serveInFlight serves a server and returns once its one request has reached the
// handler, which answers when release is closed.
func serveInFlight(t *testing.T, timeout time.Duration) *inFlight {
	t.Helper()

	f := &inFlight{
		release:  make(chan struct{}),
		canceled: make(chan struct{}),
		served:   make(chan error, 1),
		result:   make(chan clientResult, 1),
	}

	entered := make(chan struct{})
	router := testRouter(t)
	router.Backend().Handle(http.MethodGet, "/slow", http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		close(entered)

		select {
		case <-f.release:
			_, _ = io.WriteString(w, "finished")
		case <-r.Context().Done():
			close(f.canceled)
		}
	}))

	srv, err := NewHTTPServer(t.Context(), &Config{ShutdownTimeout: config.Duration(timeout)}, router)
	must.NoError(t, err)
	f.srv = srv

	ctx, cancel := context.WithCancel(t.Context())
	f.cancel = cancel
	t.Cleanup(func() {
		cancel()
		_ = srv.httpServer.Close()
	})

	go func() { f.served <- srv.Serve(ctx) }()

	addrCtx, addrCancel := context.WithTimeout(t.Context(), waitLimit)
	defer addrCancel()

	addr, err := srv.Addr(addrCtx)
	must.NoError(t, err)

	req, err := http.NewRequestWithContext(t.Context(), http.MethodGet, "http://"+addr.String()+"/slow", http.NoBody)
	must.NoError(t, err)

	transport := &http.Transport{}
	t.Cleanup(transport.CloseIdleConnections)

	go func() {
		res, doErr := transport.RoundTrip(req)
		if doErr != nil {
			f.result <- clientResult{err: doErr}
			return
		}

		body, readErr := io.ReadAll(res.Body)
		_ = res.Body.Close()
		f.result <- clientResult{body: string(body), err: readErr}
	}()

	receive(t, entered, "the request to reach its handler")

	return f
}

func TestServer_Serve_ContextDone(T *testing.T) {
	T.Parallel()

	T.Run("an idle server returns without error", func(t *testing.T) {
		t.Parallel()

		srv, err := NewHTTPServer(t.Context(), &Config{}, testRouter(t))
		must.NoError(t, err)

		ctx, cancel := context.WithCancel(t.Context())
		defer cancel()

		served := make(chan error, 1)
		go func() { served <- srv.Serve(ctx) }()

		_, err = srv.Addr(t.Context())
		must.NoError(t, err)

		cancel()
		test.NoError(t, receive(t, served, "Serve to return"))
	})

	T.Run("a request in flight completes before Serve returns", func(t *testing.T) {
		t.Parallel()

		f := serveInFlight(t, waitLimit)
		f.cancel()

		select {
		case err := <-f.served:
			t.Fatalf("Serve returned with a request in flight: %v", err)
		case <-time.After(100 * time.Millisecond):
		}

		close(f.release)

		res := receive(t, f.result, "the response")
		must.NoError(t, res.err)
		test.EqOp(t, "finished", res.body)
		test.NoError(t, receive(t, f.served, "Serve to return"))
	})

	T.Run("a request that outlasts the timeout is cut off", func(t *testing.T) {
		t.Parallel()

		f := serveInFlight(t, 50*time.Millisecond)
		f.cancel()

		test.ErrorIs(t, receive(t, f.served, "Serve to return"), context.DeadlineExceeded)
		test.Error(t, receive(t, f.result, "the connection to close").err)
		receive(t, f.canceled, "the handler to be cancelled")
	})

	T.Run("an explicit Shutdown during the drain is safe", func(t *testing.T) {
		t.Parallel()

		f := serveInFlight(t, waitLimit)

		shutdown := make(chan error, 1)
		go func() { shutdown <- f.srv.Shutdown(t.Context()) }()
		f.cancel()
		close(f.release)

		must.NoError(t, receive(t, f.result, "the response").err)
		test.NoError(t, receive(t, shutdown, "Shutdown to return"))
		test.NoError(t, receive(t, f.served, "Serve to return"))
	})
}

func TestServer_Shutdown_ContextExpiry(T *testing.T) {
	T.Parallel()

	T.Run("an expired context closes the connections still open", func(t *testing.T) {
		t.Parallel()

		f := serveInFlight(t, waitLimit)

		ctx, cancel := context.WithCancel(t.Context())
		cancel()

		shutdown := make(chan error, 1)
		go func() { shutdown <- f.srv.Shutdown(ctx) }()

		test.ErrorIs(t, receive(t, shutdown, "Shutdown to return"), context.Canceled)
		test.Error(t, receive(t, f.result, "the connection to close").err)
		receive(t, f.canceled, "the handler to be cancelled")
		test.NoError(t, receive(t, f.served, "Serve to return"))
	})
}
