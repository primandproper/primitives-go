package grpc

import (
	"context"
	"crypto/tls"
	"errors"
	"fmt"
	"math"
	"net"
	"strings"
	"time"

	"github.com/primandproper/primitives-go/v3/config"
	perrors "github.com/primandproper/primitives-go/v3/errors"
	"github.com/primandproper/primitives-go/v3/observability/logging"
	"github.com/primandproper/primitives-go/v3/observability/tracing"
	"github.com/primandproper/primitives-go/v3/server/internal/bound"
	"github.com/primandproper/primitives-go/v3/server/internal/drain"
	"github.com/primandproper/primitives-go/v3/server/internal/tlspolicy"

	"go.opentelemetry.io/contrib/instrumentation/google.golang.org/grpc/otelgrpc"
	"google.golang.org/grpc"
	"google.golang.org/grpc/credentials"
	"google.golang.org/grpc/health/grpc_health_v1"
	"google.golang.org/grpc/keepalive"
	"google.golang.org/grpc/reflection"
	"google.golang.org/grpc/status"
)

const (
	defaultServiceName = "grpc_server"

	// DefaultMaxMessageSize bounds a single message in either direction, in
	// bytes. It is grpc-go's receive default applied to send as well.
	//
	// grpc-go's own pair is asymmetric: receive is bounded at 4 MiB and send at
	// math.MaxInt32, which is no bound at all. A server on those defaults will
	// marshal and send a response that no default-configured client can read,
	// and the ResourceExhausted lands on the caller — in a process the service
	// owner may not operate, with nothing in the server's logs or traces to say
	// a response was ever too large. Bounding send at the same 4 MiB moves that
	// failure to the handler that produced the oversized message.
	DefaultMaxMessageSize = 4 << 20

	// UnboundedMessageSize is the largest bound gRPC can be given, and the value
	// to name to opt out of bounding a direction at all. It is what grpc-go uses
	// for its own send default.
	UnboundedMessageSize = math.MaxInt32

	// DefaultShutdownTimeout is how long Serve lets in-flight RPCs finish once
	// its context is done, when Config.ShutdownTimeout is unset.
	DefaultShutdownTimeout = 30 * time.Second

	// DefaultMaxConcurrentStreams bounds the RPCs one client connection may have
	// open at once. grpc-go's own default is no bound, which lets a single
	// connection hold as many handlers open as it likes. A client that reaches
	// the bound queues further calls until a stream closes.
	//
	// WithServerOptions(grpc.MaxConcurrentStreams(n)) overrides it.
	DefaultMaxConcurrentStreams = 250

	// DefaultKeepaliveMinTime is the shortest interval at which a client may send
	// keepalive pings. One that pings more often is disconnected. grpc-go's own
	// default is five minutes, and it refuses pings on a connection with no RPCs
	// in flight, which this package permits.
	//
	// WithServerOptions(grpc.KeepaliveEnforcementPolicy(p)) overrides both.
	DefaultKeepaliveMinTime = 30 * time.Second

	// hardStopGrace is how long a forced stop waits for the RPCs it cancelled to
	// return before leaving them behind.
	hardStopGrace = 250 * time.Millisecond
)

type (
	Config struct {
		TLSCertificateFile    string `env:"TLS_CERTIFICATE_FILEPATH"     json:"tlsCertificate,omitempty"    yaml:"tlsCertificate,omitempty"`
		TLSCertificateKeyFile string `env:"TLS_CERTIFICATE_KEY_FILEPATH" json:"tlsCertificateKey,omitempty" yaml:"tlsCertificateKey,omitempty"`

		// MaxReceiveMessageSize bounds a single received message, in bytes.
		// Zero takes DefaultMaxMessageSize; UnboundedMessageSize removes the
		// bound. It is a deployment-time number because it depends on the
		// payloads a service actually carries, not on its code.
		MaxReceiveMessageSize int `env:"MAX_RECEIVE_MESSAGE_SIZE" json:"maxReceiveMessageSize,omitempty" yaml:"maxReceiveMessageSize,omitempty"`

		// MaxSendMessageSize bounds a single sent message, in bytes, on the same
		// terms. A denormalized read model is the usual reason to raise it: a
		// full page of embedded records is larger than a client's own 4 MiB
		// receive default long before anything looks wrong on the server.
		MaxSendMessageSize int `env:"MAX_SEND_MESSAGE_SIZE" json:"maxSendMessageSize,omitempty" yaml:"maxSendMessageSize,omitempty"`

		// ShutdownTimeout bounds the drain Serve begins when its context is done.
		// Unset, it takes DefaultShutdownTimeout. An explicit Shutdown is bounded
		// by the context it is given instead.
		ShutdownTimeout config.Duration `env:"SHUTDOWN_TIMEOUT" json:"shutdownTimeout,omitempty" yaml:"shutdownTimeout,omitempty"`

		Port uint16 `env:"PORT" json:"port,omitempty" yaml:"port,omitempty"`

		// AllowTLS12 lowers the TLS floor from 1.3 to 1.2. It exists for a load
		// balancer that cannot speak TLS 1.3 to its backends, such as an AWS
		// Application Load Balancer with no HTTPS listener on a TLS 1.3 security
		// policy. It cannot be combined with RequirePostQuantumKeyExchange.
		AllowTLS12 bool `env:"ALLOW_TLS12" json:"allowTLS12,omitempty" yaml:"allowTLS12,omitempty"`

		// RequirePostQuantumKeyExchange refuses a TLS client that offers no hybrid
		// post-quantum key exchange, rather than falling back to a classical one.
		// It is for a deployment that controls both ends. Like AllowTLS12 it
		// shapes TLS where it is served, and does not turn TLS on.
		RequirePostQuantumKeyExchange bool `env:"REQUIRE_POST_QUANTUM_KEY_EXCHANGE" json:"requirePostQuantumKeyExchange,omitempty" yaml:"requirePostQuantumKeyExchange,omitempty"`
	}

	Server struct {
		logger         logging.Logger
		config         *Config
		grpcServer     *grpc.Server
		tracerProvider tracing.Provider
		bound          bound.Address
		httpCalls      httpCalls

		maxReceiveMessageSize int
	}

	// RegistrationFunc is i.e. protobuf.RegisterSomeExampleServiceServer(grpcServer, &exampleServiceServerImpl{}).
	RegistrationFunc func(*grpc.Server)
)

// NewGRPCServer builds a gRPC server.
//
// It takes a context and validates the config, matching NewHTTPServer. The
// Config has had a ValidateWithContext for as long as it has had a TLS pair, and
// nothing called it — so naming a certificate without its key, which this
// constructor reads as "TLS was not configured", started a plaintext server that
// looked from its config like a TLS one.
func NewGRPCServer(
	ctx context.Context,
	cfg *Config,
	unaryServerInterceptors []grpc.UnaryServerInterceptor,
	streamServerInterceptors []grpc.StreamServerInterceptor,
	registrationFunctions []RegistrationFunc,
	opts ...Option,
) (*Server, error) {
	if cfg == nil {
		return nil, perrors.ErrNilInputParameter
	}

	if err := cfg.ValidateWithContext(ctx); err != nil {
		return nil, perrors.Wrap(err, "validating gRPC server config")
	}

	resolved := cfg.WithDefaults()
	o := newOptions(opts)
	logger := o.logger

	maxReceive, err := resolveMessageSize("receive", resolved.MaxReceiveMessageSize, o.maxReceiveMessageSize)
	if err != nil {
		return nil, err
	}

	maxSend, err := resolveMessageSize("send", resolved.MaxSendMessageSize, o.maxSendMessageSize)
	if err != nil {
		return nil, err
	}

	// Recovery goes first, which grpc-go's chaining makes outermost, so a panic
	// in any interceptor after it is recovered as well as one in a handler.
	var (
		unary  []grpc.UnaryServerInterceptor
		stream []grpc.StreamServerInterceptor
	)
	if !o.withoutRecovery {
		unary = append(unary, RecoveryInterceptor(logger))
		stream = append(stream, StreamRecoveryInterceptor(logger))
	}
	unary = append(append(unary, LoggingInterceptor(logger)), unaryServerInterceptors...)
	stream = append(append(stream, StreamLoggingInterceptor(logger)), streamServerInterceptors...)

	tp := tracing.EnsureTracerProvider(o.tracerProvider)
	serverOpts := []grpc.ServerOption{
		grpc.StatsHandler(otelgrpc.NewServerHandler(otelgrpc.WithTracerProvider(tp))),
		grpc.ChainUnaryInterceptor(unary...),
		grpc.ChainStreamInterceptor(stream...),
		grpc.MaxRecvMsgSize(maxReceive),
		grpc.MaxSendMsgSize(maxSend),
		grpc.MaxConcurrentStreams(DefaultMaxConcurrentStreams),
		grpc.KeepaliveEnforcementPolicy(keepalive.EnforcementPolicy{
			MinTime:             DefaultKeepaliveMinTime,
			PermitWithoutStream: true,
		}),
	}

	if resolved.TLSCertificateKeyFile != "" && resolved.TLSCertificateFile != "" {
		serverCert, certErr := tls.LoadX509KeyPair(resolved.TLSCertificateFile, resolved.TLSCertificateKeyFile)
		if certErr != nil {
			return nil, certErr
		}

		// No client certificate is requested: this is server authentication,
		// not mutual TLS.
		tlsConfig := tlspolicy.ServerConfig(tlspolicy.Options{
			AllowTLS12:                    resolved.AllowTLS12,
			RequirePostQuantumKeyExchange: resolved.RequirePostQuantumKeyExchange,
		})
		tlsConfig.Certificates = []tls.Certificate{serverCert}

		serverOpts = append(serverOpts, grpc.Creds(credentials.NewTLS(tlsConfig)))
	}

	// The caller's options go last, because grpc-go lets a later option override
	// an earlier one.
	serverOpts = append(serverOpts, o.serverOptions...)

	grpcServer := grpc.NewServer(serverOpts...)
	for _, rf := range registrationFunctions {
		rf(grpcServer)
	}

	if o.healthRegistry != nil {
		grpc_health_v1.RegisterHealthServer(grpcServer, NewHealthService(o.healthRegistry))
	}

	if o.reflection {
		reflection.Register(grpcServer)
	}

	name := defaultServiceName
	if o.serviceName != "" {
		name = o.serviceName
	}

	return &Server{
		logger:                logging.NewNamedLogger(logger, name),
		config:                &resolved,
		grpcServer:            grpcServer,
		tracerProvider:        tp,
		maxReceiveMessageSize: maxReceive,
	}, nil
}

// MaxReceiveMessageSize is the bound on a single received message the server
// was built with: WithMaxReceiveMessageSize if one was named, else
// Config.MaxReceiveMessageSize, else DefaultMaxMessageSize.
//
// It is how something serving calls into the server from in front of it learns
// the server's limit rather than keeping a second copy that could disagree.
// server/grpcweb reads it to cap a request body before dispatch.
func (s *Server) MaxReceiveMessageSize() int {
	return s.maxReceiveMessageSize
}

// resolveMessageSize settles one direction's message-size bound: the Option if
// one was named, else the Config field, which WithDefaults has already filled in.
// The Option wins because caller options are applied last everywhere else in this
// module.
//
// Zero from either source means "not configured" rather than "reject
// everything", since a server bounded at zero bytes cannot answer a single call
// and nobody asks for that on purpose. A bound that gRPC cannot express — below
// zero, or past UnboundedMessageSize, which is the ceiling the wire's length
// prefix imposes — is refused here rather than silently clamped, because a
// server running under a bound nobody asked for is the failure this whole
// setting exists to make visible.
func resolveMessageSize(direction string, configured, override int) (int, error) {
	size := configured
	if override != 0 {
		size = override
	}

	if size < 0 || size > UnboundedMessageSize {
		return 0, perrors.Errorf("max %s message size %d is outside [0, %d]", direction, size, UnboundedMessageSize)
	}

	return size, nil
}

// Shutdown stops the server gracefully, then flushes the spans its RPCs
// produced — the same order as the HTTP sibling, and for the same reason: spans
// from RPCs that complete during draining are lost if the flush runs first.
//
// Like the HTTP sibling it flushes the tracer provider without shutting it
// down. The provider is shared with whatever else the process is still taking
// down, and closing an exporter one server happens to be finished with would
// blind all of it. Its owner shuts it down last.
//
// In-flight RPCs, including those served through ServeHTTP, are given until ctx
// is done to finish. If ctx expires first the server is stopped hard and the
// context's error is returned, so a caller can tell a clean drain from a forced
// one. A hard stop closes the connections and cancels the RPCs, but does not wait
// for a handler that ignores its cancelled context.
//
// It may be called while Serve is draining because its own context is done.
// Both drain the same server, so whichever deadline passes first ends the drain
// for both, and is reported by the call it belonged to.
func (s *Server) Shutdown(ctx context.Context) error {
	stopped := make(chan struct{})
	go func() {
		// Calls arriving through ServeHTTP are drained first, because
		// GracefulStop does not drain them: it closes their transports, which
		// cancels the call and discards its response. The listener keeps
		// accepting while they finish, and GracefulStop drains what it took.
		s.httpCalls.drain()
		s.grpcServer.GracefulStop()
		close(stopped)
	}()

	var err error
	select {
	case <-stopped:
	case <-ctx.Done():
		// GracefulStop, or the ServeHTTP drain ahead of it, is still blocked on
		// in-flight RPCs; Stop unblocks both by cancelling them.
		//
		// Neither is waited for without a bound. GracefulStop returns only once
		// every handler has, and holds the lock Stop needs while it waits, so a
		// handler that ignores cancellation would hold up both.
		go s.grpcServer.Stop()

		select {
		case <-stopped:
		case <-time.After(hardStopGrace):
			s.logger.Info("gRPC handlers were still running after a hard stop")
		}

		err = ctx.Err()
	}

	if flushErr := s.tracerProvider.ForceFlush(ctx); flushErr != nil {
		s.logger.Error("flushing traces", flushErr)
	}

	return err
}

// Serve serves gRPC traffic until Shutdown is called or ctx is done.
//
// When ctx is done it shuts the server down as Shutdown does, giving in-flight
// RPCs Config.ShutdownTimeout to finish, and returns once they have. If they have
// not by then the server is stopped hard and the error says so.
//
// A graceful stop reports nil; every other failure is returned. It used to
// return nothing, and the only sentinel it checked was net/http's
// ErrServerClosed — which gRPC never returns — so a bind failure or a dead
// server was completely silent.
func (s *Server) Serve(ctx context.Context) (err error) {
	// Every exit settles the bound address, so a failed bind — or anything added
	// ahead of it later — ends an Addr wait. After a successful bind this is a
	// no-op: only the first settlement counts.
	defer func() { s.bound.Settle(nil, err) }()

	var lc net.ListenConfig
	lis, err := lc.Listen(ctx, "tcp", fmt.Sprintf(":%d", s.config.Port))
	if err != nil {
		return perrors.Wrap(err, "binding gRPC listener")
	}

	s.bound.Settle(lis.Addr(), nil)

	s.logger.WithValue("address", lis.Addr().String()).Info("Listening for GRPC requests")

	return drain.Serve(ctx, s.config.ShutdownTimeout.Duration(), func() error {
		// grpc.ErrServerStopped is what Stop and GracefulStop produce, and is the
		// only "this is a normal shutdown" answer this server can get.
		if serveErr := s.grpcServer.Serve(lis); serveErr != nil && !errors.Is(serveErr, grpc.ErrServerStopped) {
			return perrors.Wrap(serveErr, "serving gRPC traffic")
		}

		return nil
	}, s.Shutdown)
}

// Addr is the address Serve bound, once it has.
//
// It is what makes Port 0 usable: the OS chooses the port, and this is how a
// caller learns which one — a test standing the server up beside others, or a
// harness dialing a service it assembled. Configuring a port reserved by
// binding :0 elsewhere and closing it is a race this closes.
//
// It blocks until Serve has tried to bind. A failed bind returns that failure
// rather than leaving the caller to wait out ctx, and a ctx that ends first
// returns its error. Only the first Serve is reported.
func (s *Server) Addr(ctx context.Context) (net.Addr, error) {
	return s.bound.Wait(ctx)
}

// healthProbeMethodPrefix is the gRPC health service every load balancer and
// Kubernetes probe calls on a timer. The HTTP sibling filters its probe paths
// out of both spans and logs; this filters the equivalent here, which otherwise
// made up the overwhelming majority of the lines these interceptors emitted.
const healthProbeMethodPrefix = "/grpc.health.v1.Health/"

// logRPC emits one line for a completed RPC.
//
// A failed RPC used to be reported as "error": 1 — no error, no code, no
// message — so the log said an RPC had failed and nothing whatsoever about how.
// The status code is the part an operator acts on: InvalidArgument is the
// caller's problem and Internal is this service's.
func logRPC(l logging.Logger, kind, fullMethod string, elapsed time.Duration, err error) {
	if strings.HasPrefix(fullMethod, healthProbeMethodPrefix) {
		return
	}

	values := map[string]any{
		"rpc.method":  fullMethod,
		"rpc.kind":    kind,
		"rpc.code":    status.Code(err).String(),
		"elapsed":     elapsed,
		"elapsed_ms":  elapsed.Milliseconds(),
		"rpc.errored": err != nil,
	}

	if err == nil {
		l.WithValues(values).Info("rpc invoked")
		return
	}

	if s, ok := status.FromError(err); ok {
		values["rpc.message"] = s.Message()
	}

	l.WithValues(values).Error("rpc invoked", err)
}

// LoggingInterceptor logs every completed unary RPC.
func LoggingInterceptor(logger logging.Logger) grpc.UnaryServerInterceptor {
	l := logging.EnsureLogger(logger)

	return func(ctx context.Context, req any, info *grpc.UnaryServerInfo, handler grpc.UnaryHandler) (any, error) {
		start := time.Now()
		result, err := handler(ctx, req)

		logRPC(l, "unary", info.FullMethod, time.Since(start), err)

		return result, err
	}
}

// StreamLoggingInterceptor logs every completed streaming RPC.
//
// The unary side has been logged since this package existed and the stream side
// was not logged at all, so a service whose API is mostly streams had no record
// that any of it had been called.
func StreamLoggingInterceptor(logger logging.Logger) grpc.StreamServerInterceptor {
	l := logging.EnsureLogger(logger)

	return func(srv any, ss grpc.ServerStream, info *grpc.StreamServerInfo, handler grpc.StreamHandler) error {
		start := time.Now()
		err := handler(srv, ss)

		logRPC(l, "stream", info.FullMethod, time.Since(start), err)

		return err
	}
}
