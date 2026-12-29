package grpc

import (
	"context"
	"testing"
	"time"

	"github.com/primandproper/primitives-go/v3/config"

	"github.com/shoenig/test"
	"github.com/shoenig/test/must"
	"google.golang.org/grpc"
	"google.golang.org/grpc/credentials/insecure"
	"google.golang.org/grpc/health"
	"google.golang.org/grpc/health/grpc_health_v1"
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

// inFlight is a served server with one RPC inside its handler.
type inFlight struct {
	srv     *Server
	cancel  context.CancelFunc
	release chan struct{}
	served  chan error
	result  chan error
}

// serveInFlight serves a server and returns once its one RPC has reached the
// handler, which answers when release is closed. A stubborn handler ignores its
// context being cancelled.
func serveInFlight(t *testing.T, timeout time.Duration, stubborn bool) *inFlight {
	t.Helper()

	f := &inFlight{
		release: make(chan struct{}),
		served:  make(chan error, 1),
		result:  make(chan error, 1),
	}

	entered := make(chan struct{})
	block := func(ctx context.Context, req any, _ *grpc.UnaryServerInfo, handler grpc.UnaryHandler) (any, error) {
		close(entered)

		done := ctx.Done()
		if stubborn {
			done = nil
		}

		select {
		case <-f.release:
			return handler(ctx, req)
		case <-done:
			return nil, ctx.Err()
		}
	}

	srv, err := NewGRPCServer(
		t.Context(),
		&Config{ShutdownTimeout: config.Duration(timeout)},
		[]grpc.UnaryServerInterceptor{block},
		nil,
		[]RegistrationFunc{func(s *grpc.Server) { grpc_health_v1.RegisterHealthServer(s, health.NewServer()) }},
	)
	must.NoError(t, err)
	f.srv = srv

	ctx, cancel := context.WithCancel(t.Context())
	f.cancel = cancel
	t.Cleanup(cancel)

	go func() { f.served <- srv.Serve(ctx) }()

	addrCtx, addrCancel := context.WithTimeout(t.Context(), waitLimit)
	defer addrCancel()

	addr, err := srv.Addr(addrCtx)
	must.NoError(t, err)

	conn, err := grpc.NewClient(addr.String(), grpc.WithTransportCredentials(insecure.NewCredentials()))
	must.NoError(t, err)
	t.Cleanup(func() { _ = conn.Close() })

	go func() {
		_, callErr := grpc_health_v1.NewHealthClient(conn).Check(t.Context(), &grpc_health_v1.HealthCheckRequest{})
		f.result <- callErr
	}()

	receive(t, entered, "the RPC to reach its handler")

	return f
}

func TestServer_Serve_ContextDone(T *testing.T) {
	T.Parallel()

	T.Run("an idle server returns without error", func(t *testing.T) {
		t.Parallel()

		srv, err := NewGRPCServer(t.Context(), &Config{}, nil, nil, nil)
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

	T.Run("an RPC in flight completes before Serve returns", func(t *testing.T) {
		t.Parallel()

		f := serveInFlight(t, waitLimit, false)
		f.cancel()

		select {
		case err := <-f.served:
			t.Fatalf("Serve returned with an RPC in flight: %v", err)
		case <-time.After(100 * time.Millisecond):
		}

		close(f.release)

		test.NoError(t, receive(t, f.result, "the response"))
		test.NoError(t, receive(t, f.served, "Serve to return"))
	})

	T.Run("an RPC that outlasts the timeout is cut off", func(t *testing.T) {
		t.Parallel()

		f := serveInFlight(t, 50*time.Millisecond, false)
		f.cancel()

		test.ErrorIs(t, receive(t, f.served, "Serve to return"), context.DeadlineExceeded)
		test.Error(t, receive(t, f.result, "the RPC to fail"))
	})

	T.Run("a handler that ignores cancellation does not hold Serve", func(t *testing.T) {
		t.Parallel()

		f := serveInFlight(t, 50*time.Millisecond, true)
		defer close(f.release)
		f.cancel()

		test.ErrorIs(t, receive(t, f.served, "Serve to return"), context.DeadlineExceeded)
		test.Error(t, receive(t, f.result, "the RPC to fail"))
	})

	T.Run("an explicit Shutdown during the drain is safe", func(t *testing.T) {
		t.Parallel()

		f := serveInFlight(t, waitLimit, false)

		shutdown := make(chan error, 1)
		go func() { shutdown <- f.srv.Shutdown(t.Context()) }()
		f.cancel()
		close(f.release)

		test.NoError(t, receive(t, f.result, "the response"))
		test.NoError(t, receive(t, shutdown, "Shutdown to return"))
		test.NoError(t, receive(t, f.served, "Serve to return"))
	})
}

func TestServer_Shutdown_ExpiredWithRPCInFlight(T *testing.T) {
	T.Parallel()

	for name, stubborn := range map[string]bool{
		"a handler that honors cancellation":  false,
		"a handler that ignores cancellation": true,
	} {
		T.Run(name, func(t *testing.T) {
			t.Parallel()

			f := serveInFlight(t, waitLimit, stubborn)
			defer close(f.release)

			ctx, cancel := context.WithCancel(t.Context())
			cancel()

			shutdown := make(chan error, 1)
			go func() { shutdown <- f.srv.Shutdown(ctx) }()

			test.ErrorIs(t, receive(t, shutdown, "Shutdown to return"), context.Canceled)
			test.Error(t, receive(t, f.result, "the RPC to fail"))
		})
	}
}
