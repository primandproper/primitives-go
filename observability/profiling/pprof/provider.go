// Package pprof implements profiling.Provider by serving net/http/pprof from a
// dedicated HTTP server.
//
// # This endpoint is not authenticated
//
// The server listens on its own address (127.0.0.1:6060 by default) and serves
// /debug/pprof/* to anyone who can reach it, with no credential of any kind.
// Everything there is sensitive to some degree — a heap profile carries live
// allocation shapes, /debug/pprof/cmdline returns the process's arguments, and a
// CPU profile blocks for its whole duration, which anyone can request repeatedly.
// So it listens on loopback unless Config.Address says otherwise, and an address
// that does belongs behind whatever the deployment uses to keep an admin port
// private. It must not be published alongside the service's own listener.
//
// Profiles are pulled, not pushed: somebody has to fetch one while the
// interesting behavior is still happening. For a profile that exists after the
// fact, the pyroscope sibling pushes continuously instead.
//
// Enabling the mutex or block profiles sets the runtime's sampling rate for the
// whole process, not for this server, and both cost something on every
// contended lock. They are off by default for that reason.
//
// The server is listening by the time NewProfilingProvider returns, so a port
// already in use is the constructor's error. Shutdown stops the server.
package pprof

import (
	"context"
	"net"
	"net/http"
	"net/http/pprof"
	"runtime"
	"strconv"
	"time"

	"github.com/primandproper/primitives-go/v3/errors"
	"github.com/primandproper/primitives-go/v3/observability/logging"
	"github.com/primandproper/primitives-go/v3/observability/profiling"
)

// NewProfilingProvider starts an HTTP server exposing the /debug/pprof endpoints
// and returns the provider that stops it.
//
// A nil Config is an error rather than a noop, for the same reason the pyroscope
// provider refuses one: a provider that profiles nothing is indistinguishable
// from one that works until somebody goes looking for a profile.
func NewProfilingProvider(ctx context.Context, cfg *Config, opts ...Option) (*Provider, error) {
	if cfg == nil {
		return nil, errors.Wrap(errors.ErrNilInputParameter, "nil pprof config")
	}

	logger := logging.EnsureLogger(newOptions(opts).logger)
	resolved := cfg.WithDefaults()

	// Bound before anything process-wide is changed, so that a failure leaves
	// nothing behind.
	addr := net.JoinHostPort(resolved.Address, strconv.FormatUint(uint64(resolved.Port), 10))

	var lc net.ListenConfig
	listener, err := lc.Listen(ctx, "tcp", addr)
	if err != nil {
		return nil, errors.Wrapf(err, "listening for pprof on %q", addr)
	}

	if resolved.EnableMutexProfile {
		runtime.SetMutexProfileFraction(5)
	}
	if resolved.EnableBlockProfile {
		runtime.SetBlockProfileRate(5)
	}

	mux := http.NewServeMux()
	mux.HandleFunc("/debug/pprof/", pprof.Index)
	mux.HandleFunc("/debug/pprof/cmdline", pprof.Cmdline)
	mux.HandleFunc("/debug/pprof/profile", pprof.Profile)
	mux.HandleFunc("/debug/pprof/symbol", pprof.Symbol)
	mux.HandleFunc("/debug/pprof/trace", pprof.Trace)

	p := &Provider{
		server: &http.Server{
			ReadHeaderTimeout: 5 * time.Second,
			Addr:              addr,
			Handler:           mux,
		},
		logger: logger,
		served: make(chan struct{}),
	}

	go p.serve(listener)

	logger.WithValue("addr", listener.Addr().String()).Info("pprof HTTP server listening")

	return p, nil
}

var _ profiling.Provider = (*Provider)(nil)

// Provider is the net/http/pprof profiling.Provider implementation. It is
// exported, and returned by NewProfilingProvider, so a caller who has chosen
// pprof can depend on that choice rather than on the interface every profiler
// shares.
type Provider struct {
	server *http.Server
	logger logging.Logger
	// served is closed once serve has returned and the listener is closed.
	served chan struct{}
}

// serve answers requests on listener until Shutdown.
func (p *Provider) serve(listener net.Listener) {
	defer close(p.served)

	if err := p.server.Serve(listener); err != nil && !errors.Is(err, http.ErrServerClosed) {
		p.logger.Error("serving pprof", err)
	}
}

// Shutdown stops the server, waiting for profiles being served until ctx is done.
func (p *Provider) Shutdown(ctx context.Context) error {
	if err := p.server.Shutdown(ctx); err != nil {
		return errors.Wrap(err, "shutting down pprof server")
	}

	// A Shutdown that arrives before the goroutine has called Serve leaves the
	// closing of the listener to Serve, so the port is free only after it returns.
	<-p.served

	p.logger.Info("stopped pprof server")

	return nil
}
