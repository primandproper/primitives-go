package http

import (
	"context"
	"errors"
	"fmt"
	"net"
	"net/http"
	"time"

	perrors "github.com/primandproper/primitives-go/v3/errors"
	"github.com/primandproper/primitives-go/v3/observability/logging"
	"github.com/primandproper/primitives-go/v3/observability/tracing"
	"github.com/primandproper/primitives-go/v3/routing"
	"github.com/primandproper/primitives-go/v3/server/internal/bound"
	"github.com/primandproper/primitives-go/v3/server/internal/drain"
	"github.com/primandproper/primitives-go/v3/server/internal/tlspolicy"
)

const defaultLoggerName = "api_server"

var _ Server = (*APIServer)(nil)

type (
	Server interface {
		// Serve binds the listener and serves until Shutdown is called or the
		// context is done, in which case it drains in-flight requests before
		// returning. A graceful close reports no error.
		Serve(ctx context.Context) error
		// Shutdown drains in-flight requests, then flushes the spans they
		// produced. If ctx expires first the connections still open are closed
		// and ctx's error is returned. It does not shut the tracer provider
		// down; see the method.
		Shutdown(ctx context.Context) error
		Router() *routing.Router
	}

	// APIServer is our API http server. It is exported, and returned by
	// NewHTTPServer, so a caller can depend on the server it built rather than on
	// the Server seam — matching server/grpc, whose NewGRPCServer has always
	// returned its own *Server.
	APIServer struct {
		logger         logging.Logger
		router         *routing.Router
		httpServer     *http.Server
		tracerProvider tracing.Provider
		config         *Config
		bound          bound.Address
	}
)

// NewHTTPServer builds a new server instance.
//
// serverSettings may be nil, which is treated as a zero-valued Config. The
// config is validated: a server that never binds because Port was unset should
// fail here rather than at the first request that does not arrive.
//
// A nil router is errors.ErrNilInputParameter: Serve would have nothing to
// serve.
//
// The service name comes from WithServiceName, not a positional argument, so it
// sits with the other observability wiring — and matches the gRPC sibling.
//
// WithHealthRegistry and WithVersionEndpoint mount the operational routes on
// the router's backend, outside the OpenAPI document. Without them the router is
// left exactly as it was handed over.
func NewHTTPServer(
	ctx context.Context,
	serverSettings *Config,
	router *routing.Router,
	opts ...Option,
) (*APIServer, error) {
	if router == nil {
		return nil, perrors.Wrap(perrors.ErrNilInputParameter, "http server router")
	}

	if serverSettings == nil {
		serverSettings = &Config{}
	}

	if err := serverSettings.ValidateWithContext(ctx); err != nil {
		return nil, perrors.Wrap(err, "validating http server config")
	}

	resolved := serverSettings.WithDefaults()
	o := newOptions(opts)

	loggerName := defaultLoggerName
	if o.serviceName != "" {
		loggerName = o.serviceName
	}
	srv := &APIServer{
		config: &resolved,

		// infra things,
		router:         router,
		logger:         logging.NewNamedLogger(o.logger, loggerName),
		httpServer:     provideStdLibHTTPServer(&resolved),
		tracerProvider: tracing.EnsureTracerProvider(o.tracerProvider),
	}

	// The operational routes are mounted before anything else this constructor
	// registers, so a service whose router is otherwise empty still answers a
	// probe.
	operationalOpts := []Option{WithLogger(srv.logger)}
	if o.verboseReadiness {
		operationalOpts = append(operationalOpts, WithVerboseReadiness())
	}

	mountOperationalEndpoints(router.Backend(), o.healthRegistry, o.versionRoute, operationalOpts...)

	if resolved.AppleAppSiteAssociation.Enabled() {
		// Registered on the backend rather than through routing's typed registration:
		// the response shape is dictated by Apple, so it must not be enveloped, and it
		// isn't part of the service's API surface, so it doesn't belong in the OpenAPI
		// document either.
		router.Backend().Handle(
			http.MethodGet,
			AppleAppSiteAssociationPath,
			AppleAppSiteAssociationHandler(
				resolved.AppleAppSiteAssociation,
				WithLogger(srv.logger),
				WithTracerProvider(srv.tracerProvider),
			),
		)
	}

	return srv, nil
}

// Router returns the router.
func (s *APIServer) Router() *routing.Router {
	return s.router
}

// Shutdown drains in-flight requests and flushes the spans they produced.
//
// In-flight requests are given until ctx is done to finish. If ctx expires
// first the connections still open are closed, which cancels their requests'
// contexts, and ctx's error is returned, so a caller can tell a clean drain from
// a forced one. Hijacked connections are not the server's to close.
//
// It may be called while Serve is draining because its own context is done.
// Both drain the same server, so whichever deadline passes first ends the drain
// for both, and is reported by the call it belonged to.
//
// It flushes but does not shut the tracer provider down. The provider was
// handed to this server, not built by it, and shutting it down closes the
// exporter for everything else that shares it: the gRPC sibling that is still
// draining, and every background loop whose Close runs after ingress stops. A
// server that shut it down made itself the last thing in the process that could
// be traced, which is the opposite of what a shutdown wants — the shutdown is
// the part worth tracing. Whoever built the provider shuts it down;
// observability.Pillars.Shutdown is that owner, and service.Service runs it
// last.
func (s *APIServer) Shutdown(ctx context.Context) error {
	// Drain in-flight requests first, then flush — otherwise spans from requests
	// that complete during draining are lost because the flush already ran.
	err := s.httpServer.Shutdown(ctx)
	if err != nil {
		// net/http gives up waiting and leaves the connections open, so without
		// this the handlers would run on past the deadline.
		if closeErr := s.httpServer.Close(); closeErr != nil {
			s.logger.Error("closing http server", closeErr)
		}
	}

	if flushErr := s.tracerProvider.ForceFlush(ctx); flushErr != nil {
		s.logger.Error("flushing traces", flushErr)
	}

	return err
}

// Serve serves HTTP traffic until Shutdown is called or ctx is done.
//
// When ctx is done it shuts the server down as Shutdown does, giving in-flight
// requests Config.ShutdownTimeout to finish, and returns once they have. If they
// have not by then their connections are closed and the error says so. When
// Shutdown is called instead, Serve returns at once and the drain is Shutdown's
// to wait for.
//
// It returns the failure rather than panicking through a hard-wired panicker:
// a library cannot decide that a bind failure should take the host process
// down, and a caller that wants that can still do it from the returned error.
// A graceful close reports nil.
func (s *APIServer) Serve(ctx context.Context) (err error) {
	// Every exit settles the bound address, so a failure before the bind ends an
	// Addr wait as surely as a failed bind does. After a successful bind this is
	// a no-op: only the first settlement counts.
	defer func() { s.bound.Settle(nil, err) }()

	s.logger.Debug("setting up server")

	// The router is served as-is. Request tracing belongs to the routing backend,
	// which already installs it — otelchi for chi, otelhttp for the rest — and
	// wrapping the router here as well produced two nested server spans for every
	// request when both were handed the same provider, which is the default
	// wiring.
	//
	// The backend's is the one worth keeping: chi's reads the matched route
	// pattern, so its span names distinguish /users/{id} from /orders/{id} rather
	// than collapsing both onto the request method. The noise paths this wrapper
	// used to filter are filtered there too, by httpmw.IsUntraced.
	s.httpServer.Handler = s.router.Handler()

	// Bind the listener up front, bounded by StartupDeadline, so a slow or wedged
	// bind fails fast rather than hanging indefinitely.
	listener, err := s.listen(ctx)
	if err != nil {
		return perrors.Wrap(err, "binding listener")
	}

	s.bound.Settle(listener.Addr(), nil)

	return drain.Serve(ctx, s.config.ShutdownTimeout.Duration(), func() error { return s.serve(listener) }, s.Shutdown)
}

// serve serves on listener until the server is closed, over TLS when both
// certificate files are configured.
func (s *APIServer) serve(listener net.Listener) error {
	logger := s.logger.WithValue("address", listener.Addr().String())

	if s.config.SSLCertificateFile != "" && s.config.SSLCertificateKeyFile != "" {
		logger.Info("Listening for HTTPS requests")
		// returns ErrServerClosed on graceful close.
		if err := s.httpServer.ServeTLS(listener, s.config.SSLCertificateFile, s.config.SSLCertificateKeyFile); err != nil && !errors.Is(err, http.ErrServerClosed) {
			return perrors.Wrap(err, "serving HTTPS traffic")
		}

		return nil
	}

	logger.Info("Listening for HTTP requests")
	// returns ErrServerClosed on graceful close.
	if err := s.httpServer.Serve(listener); err != nil && !errors.Is(err, http.ErrServerClosed) {
		return perrors.Wrap(err, "serving HTTP traffic")
	}

	return nil
}

// Addr is the address Serve bound, once it has.
//
// It is what makes Port 0 usable: the OS chooses the port, and this is how a
// caller learns which one. Configuring a port reserved by binding :0 elsewhere
// and closing it is a race this closes.
//
// It blocks until Serve has tried to bind. A failed bind returns that failure
// rather than leaving the caller to wait out ctx, and a ctx that ends first
// returns its error. Only the first Serve is reported.
//
// It is on *APIServer and not on the Server interface, because adding a method
// to an interface stops every other implementation of it compiling.
func (s *APIServer) Addr(ctx context.Context) (net.Addr, error) {
	return s.bound.Wait(ctx)
}

// listen binds the TCP listener the server serves on. When StartupDeadline is
// configured it bounds the bind with that deadline, so binding cannot hang
// indefinitely during startup.
func (s *APIServer) listen(ctx context.Context) (net.Listener, error) {
	if s.config.StartupDeadline > 0 {
		var cancel context.CancelFunc
		ctx, cancel = context.WithTimeout(ctx, s.config.StartupDeadline.Duration())
		defer cancel()
	}

	var lc net.ListenConfig
	return lc.Listen(ctx, "tcp", s.httpServer.Addr)
}

const (
	// maxTimeout is the router's default request timeout. The server's write timeout must
	// exceed it, or a slow handler is killed mid-write before the router's own timeout can
	// ever fire. A router configured with a longer one needs Config.WriteTimeout raised too.
	maxTimeout  = routing.DefaultRequestTimeout
	readTimeout = 5 * time.Second
	// writeTimeout must be larger than maxTimeout so the router's default request timeout is
	// actually reachable and slow responses are not severed mid-write.
	writeTimeout = maxTimeout + 30*time.Second
	idleTimeout  = maxTimeout
)

// provideStdLibHTTPServer provides an HTTP httpServer.
func provideStdLibHTTPServer(cfg *Config) *http.Server {
	resolved := cfg.WithDefaults()

	// HTTP/2 is served over TLS alongside HTTP/1.1, as x/net/http2's
	// ConfigureServer used to arrange; net/http does it natively now. Plaintext
	// stays HTTP/1.1 only, since unencrypted HTTP/2 was never enabled here.
	var protocols http.Protocols
	protocols.SetHTTP1(true)
	protocols.SetHTTP2(true)

	srv := &http.Server{
		Protocols:    &protocols,
		Addr:         fmt.Sprintf(":%d", resolved.Port),
		ReadTimeout:  resolved.ReadTimeout.Duration(),
		WriteTimeout: resolved.WriteTimeout.Duration(),
		IdleTimeout:  resolved.IdleTimeout.Duration(),
		TLSConfig: tlspolicy.ServerConfig(tlspolicy.Options{
			AllowTLS12:                    resolved.AllowTLS12,
			RequirePostQuantumKeyExchange: resolved.RequirePostQuantumKeyExchange,
		}),
	}

	return srv
}
