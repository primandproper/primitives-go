/*
Package http is the module's HTTP server: a listener, a
[github.com/primandproper/primitives-go/v3/routing] router, a graceful shutdown,
and the handful of endpoints that belong to the process rather than to the API
it serves.

	server, err := httpserver.NewHTTPServer(ctx, cfg, router,
		httpserver.WithServiceName("api"),
		httpserver.WithHealthRegistry(registry),
		httpserver.WithVersionEndpoint(),
		httpserver.WithLogger(logger),
		httpserver.WithTracerProvider(tracerProvider))
	if err != nil {
		return err
	}

	return server.Serve(ctx)

Serve blocks until Shutdown is called or ctx is done, draining in-flight requests
before it returns in the second case. It reports a bind failure as an error
rather than panicking through a hard-wired panicker: a library cannot decide that
a port already in use should take the host process down.
[github.com/primandproper/primitives-go/v3/server/grpc] is the sibling, and the
options the two share are spelled the same way in both.

# What the process serves, as opposed to what the service serves

Three things here are not part of anybody's API, and all three mount on the
router's backend rather than through routing's typed registration — so they get
the router's middleware and stay out of the OpenAPI document a generated client
is built from:

	/healthz   LivenessHandler, a constant body, allocating nothing per probe
	/readyz    ReadinessHandler, the health registry's per-component verdict
	/version   VersionHandler, whatever -ldflags stamped into the binary

The probes are opted into with WithHealthRegistry and the version endpoint with
WithVersionEndpoint, rather than always mounted, because a service that already
answers at those paths would otherwise find them registered twice and most muxes
answer that with a panic. Each handler is also exported on its own, so a
deployment that binds a separate operational listener gives the same answers
this server would have.

The readiness body names each component and its status, and nothing about why one
is down: the route is unauthenticated and a driver's error text names internal
hosts and users. The reason is in the registry's log. WithVerboseReadiness puts it
in the body too, for a private listener.

Version is separate from the probes because it carries a different decision, not
just a different answer: the commit a process is running is useful to an
operator and is also information about the deployment, so exposing it on a public
listener is said rather than inherited.

# Static files and Universal Links

RootLevelAssetsHandler serves root-level files out of a directory, refusing
subdirectories, dotfiles and path traversal, for the single-page app whose bundle
ships beside the binary. "/" serves index.html, and WithSPAFallback serves it for
client-side routes as well. Register it last, as the catch-all.

AppleAppSiteAssociationHandler serves /.well-known/apple-app-site-association
from configuration — the document iOS fetches to associate a domain with an app.
NewHTTPServer mounts it when Config.AppleAppSiteAssociation is enabled, so
calling the handler directly is for serving the document from somewhere else. A
config that is empty or malformed yields a 404 rather than a document iOS would
reject, and a partially filled one fails validation at startup: paths scoped but
a TeamID that never made it out of the environment is the case that would
otherwise validate clean and serve nothing.

# TLS

The server serves HTTPS when Config names both SSL certificate files, and
plaintext otherwise. Over TLS the floor is TLS 1.3: a client that cannot speak it
fails the handshake.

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
deployment supplies. server/grpc serves on the same policy.

# Shutdown

There are two ways to stop the server. Cancelling Serve's context drains
in-flight requests for up to Config.ShutdownTimeout, and Serve returns when the
drain is over. Calling Shutdown drains them until the context it is given is
done. Either way, a drain that runs out of time closes the connections still open
and reports the context's error.

Shutdown drains in-flight requests and flushes their spans. It does not shut the
tracer provider down — the provider was handed to this server, not built by it,
and closing its exporter would silence the gRPC sibling still draining and every
background loop whose Close runs after ingress stops. Whoever built the provider
shuts it down;
[github.com/primandproper/primitives-go/v3/observability.Pillars.Shutdown] is that
owner, and service.Service runs it last.

# Where the handlers are not

This package serves the process's own endpoints and nothing of any consumer's
domain. Which components of this module ship an HTTP surface, and which ship a
store and stop there, is stated once in the module README under "Stores and
Transports".
*/
package http

//platform:transport server: the process: bind, serve, drain, and its own probes
