/*
Package grpc builds the gRPC server this module's services are served from: the
listener, the interceptor chain, TLS, health, and a shutdown that drains before
it flushes.

An application supplies its RegistrationFuncs and whatever interceptors it wants
and gets back a *Server with tracing and request logging already in the chain.
The platform's own interceptors are chained first, so an application interceptor
runs inside them and its work is inside the span.

# A panicking handler does not take the process with it

grpc-go does not recover on a handler's behalf. NewGRPCServer installs
RecoveryInterceptor and StreamRecoveryInterceptor outermost, ahead of the
logging interceptors, so a panic anywhere in the chain becomes a codes.Internal
status whose message is the code's name. The panic value and its stack go to
the log, never to the client. WithoutRecovery opts out, for a deployment that
installs its own.

# TLS is on only when both files are named

The server enables TLS when a certificate and its key are both configured, and
serves plaintext otherwise. That reading is why the config validates the two
together and refuses one without the other: naming a certificate and forgetting
the key is a configuration that looks like TLS and serves cleartext, and startup
is the only place that is cheap to notice.

When TLS is on the floor is TLS 1.3: a client that cannot speak it fails the
handshake. No client certificate is requested — this is server authentication,
not mutual TLS. A deployment needing mTLS supplies its own credentials with
WithServerOptions(grpc.Creds(...)), which replace any built from the config.

A TLS-terminating load balancer in front of the server is itself the client, so
it must speak TLS 1.3 to its backends. Config.AllowTLS12 lowers the floor to TLS
1.2, with ECDHE AEAD cipher suites only, for one that cannot. The common case is
an AWS Application Load Balancer, which offers its targets TLS 1.3 only if one of
its HTTPS listeners uses a TLS 1.3 security policy; without that, its traffic and
its HTTPS health checks both fail against the default floor.

The key exchange is post-quantum wherever the client can manage it: the server
offers the hybrid ML-KEM exchanges and crypto/tls prefers them, falling back to
X25519 or P-256 for a client that has neither. A session with such a client can
be recorded now and decrypted later. Config.RequirePostQuantumKeyExchange refuses
that client instead, which suits a deployment that controls both ends. The
hybrids are TLS 1.3 only, so setting it together with AllowTLS12 fails
validation.

None of this says anything about the certificate, which is whatever the
deployment supplies. server/http serves on the same policy.

A port of zero is not an error: it asks the OS for an ephemeral one, which is
what a test wants.

# Health and reflection are opt-in

WithHealthRegistry registers grpc_health_v1 backed by a healthcheck.Registry —
the same registry the HTTP server answers /readyz from, so both transports report
from one set of checkers rather than two that can disagree. Passing it alongside
an application's own grpc_health_v1 registration panics, because gRPC rejects a
service registered twice.

Reflection is off by default. It enumerates every method and message the server
exposes to anyone who can reach the port, which is a convenience in development
and an inventory of the attack surface in production.

# Message sizes are bounded in both directions

grpc-go bounds a received message at 4 MiB and a sent one at math.MaxInt32,
which is no bound at all. That pairing is worse than it looks: a server on those
defaults will marshal and send a response no default-configured client can read,
and the ResourceExhausted surfaces on the caller — under its own 4 MiB receive
default, in a process the service owner may not operate, with nothing in the
server's logs or traces to say a response was ever too large.

This package bounds both directions at DefaultMaxMessageSize, so an oversized
response fails on the server, attributable to the handler that produced it.
Raising the bound is Config.MaxReceiveMessageSize / Config.MaxSendMessageSize —
deployment-time, because the right number depends on payloads rather than on
code — or WithMaxReceiveMessageSize / WithMaxSendMessageSize, which win over the
config the way caller options do everywhere else here. Zero from either source
takes the default; UnboundedMessageSize restores grpc-go's send behavior. The
bound is per message, so a stream is bounded once per message rather than once
per RPC.

A denormalized read model is the usual reason to raise the send bound. A page of
records that each embed their related records is larger than it reads: 250 rows
of a few dozen fields apiece clears 4 MiB without anything about the query
looking unusual, and a page-size ceiling and a message-size ceiling that were
chosen independently will disagree.

Raising the server's send bound is only half of it. The bound that actually
breaks a consumer is the client's receive bound, which this module does not
build and cannot set: a caller dials with
grpc.WithDefaultCallOptions(grpc.MaxCallRecvMsgSize(n)) to match. A server
raised alone just moves the ResourceExhausted back to where it was hardest to
attribute.

# One connection cannot open unbounded streams

grpc-go sets no limit on the RPCs a single connection may have open. This package
allows DefaultMaxConcurrentStreams. It also lets clients send keepalive pings as
often as every DefaultKeepaliveMinTime, with or without an RPC in flight, and
disconnects one that pings more often.

WithServerOptions overrides either, and reaches every other grpc.ServerOption:
connection age and idle limits, buffer sizes, transport credentials. Its options
are applied after this package's own.

# Serving from an http.Handler

Server is also an http.Handler. ServeHTTP hands a request to grpc-go's
Server.ServeHTTP, so a call that arrives through an HTTP server runs through
the same interceptors, stats handler and message-size bounds as one on the
listener. server/grpcweb is what it is for: it translates gRPC-web into the
HTTP/2 gRPC request ServeHTTP requires, and reads GetServiceInfo to refuse the
streaming methods it does not serve.

# Shutdown

Shutdown drains in-flight RPCs until ctx is done, then stops hard and reports
ctx's error, so a caller can tell a clean drain from a forced one. Cancelling the
context given to Serve does the same, bounded by Config.ShutdownTimeout, and
Serve returns when the drain is over.

grpc-go's GracefulStop does not drain calls served through ServeHTTP: it closes
their transports, which cancels the call and discards its response. Shutdown
therefore waits for those first, answering any that arrive meanwhile
UNAVAILABLE, and only then stops gracefully.

It flushes the tracer provider afterwards — spans from RPCs that finish during
draining would be lost by flushing first — but does not shut the provider down,
since the provider belongs to the process rather than to this server.
*/
package grpc

//platform:transport server: the same, for gRPC
