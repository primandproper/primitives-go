// Package chi provides a routing.Backend built on go-chi/chi. chi consumes the
// "/users/{id}" placeholder syntax directly. It is given a canonical form of the
// escaped request path to match on, so a percent-escaped path value reaches the
// right route, and PathValue decodes the segment chi captured.
//
// Middleware is installed through chi.Router.Use, which takes the same plain
// func(http.Handler) http.Handler the other backends chain by hand, so this
// backend installs internal/httpmw's stack rather than a copy of it. What is
// genuinely chi's own is the OpenTelemetry step: see otelMiddleware. chi answers
// HEAD on a GET route with a 405, so resolve sends it to the GET route.
package chi

import (
	"net/http"
	"net/url"
	"sync"

	"github.com/primandproper/primitives-go/v3/internal/requesttimeout"
	"github.com/primandproper/primitives-go/v3/observability"
	"github.com/primandproper/primitives-go/v3/observability/logging"
	"github.com/primandproper/primitives-go/v3/observability/metrics"
	"github.com/primandproper/primitives-go/v3/observability/tracing"
	"github.com/primandproper/primitives-go/v3/routing"
	"github.com/primandproper/primitives-go/v3/routing/backends/internal/httpmw"
	"github.com/primandproper/primitives-go/v3/routing/backends/internal/pathvalues"

	"github.com/go-chi/chi/v5"
)

var _ routing.Backend = (*Backend)(nil)

// Backend is a chi-based implementation of routing.Backend. It is exported, and
// returned by NewBackend, so a caller who has chosen chi can depend on that
// choice rather than on the seam every router backend shares.
type Backend struct {
	mux     chi.Router
	methods httpmw.Methods
	routed  sync.Once
}

func buildChiMux(
	o11y observability.Observer,
	metricProvider metrics.Provider,
	cfg *Config,
	o *options,
) chi.Router {
	mux := chi.NewRouter()

	// The order matches httpmw.Standard, with chi's own otel step (see otel.go).
	stack := []func(http.Handler) http.Handler{
		httpmw.SecurityHeaders(o.securityHeaders),
		// AssignRequestID and ClientAddress must run before the observability
		// middleware so that logs and spans see the request ID and the client address.
		httpmw.AssignRequestID,
		httpmw.ClientAddress(o.trustedProxyHops),
		httpmw.Recovery(o11y),
	}
	stack = append(stack, otelMiddleware(cfg.ServiceName, metricProvider)...)
	stack = append(stack,
		httpmw.Logging(o11y, cfg.SilenceRouteLogging),
		requesttimeout.Limit(o.requestTimeout),
		httpmw.CORS(o11y, cfg.ValidDomains, cfg.EnableCORSForLocalhost),
		httpmw.ExactPath,
	)

	mux.Use(stack...)

	// all middleware must be defined before routes on a mux.

	return mux
}

// NewBackend constructs a chi-backed routing.Backend with the standard middleware
// and OpenTelemetry stack installed. Pass it to routing.New.
func NewBackend(cfg *Config, opts ...Option) *Backend {
	// A nil config is the zero config, not a panic. The config subpackage
	// dispatches on Provider and hands whichever sub-config happens to be set —
	// which is nil unless the deployment filled that provider's section in, so
	// every backend here got one on a perfectly ordinary configuration.
	if cfg == nil {
		cfg = &Config{}
	}

	o := newOptions(opts)
	o11y := observability.NewObserver("router", logging.EnsureLogger(o.logger), tracing.EnsureTracerProvider(o.tracerProvider))

	b := &Backend{
		mux: buildChiMux(o11y, metrics.EnsureMetricsProvider(o.metricsProvider), cfg, o),
	}

	// Both, because chi reports an unknown method as not allowed whether or not
	// the path exists.
	b.mux.NotFound(b.refuse)
	b.mux.MethodNotAllowed(b.refuse)

	return b
}

// resolve is the last middleware before chi's own routing, after any installed
// with Use, so it sees the path they left behind. It sets the two things chi
// routes on:
//
//   - The path, in canonical form. chi would otherwise compare a pattern with the
//     escaped path or the decoded one, depending on whether anything in the
//     request needed URL.RawPath.
//   - The method, which is GET for a HEAD request to a path with a GET route and
//     no HEAD route. The handler still sees a HEAD request, and net/http discards
//     the body it writes.
func (b *Backend) resolve(next http.Handler) http.Handler {
	return http.HandlerFunc(func(res http.ResponseWriter, req *http.Request) {
		rctx := chi.RouteContext(req.Context())
		req = httpmw.Rooted(req)
		rctx.RoutePath = pathvalues.Canonical(escapedRoutePath(req, rctx))

		if req.Method == http.MethodHead && !b.serves(rctx, http.MethodHead) && b.serves(rctx, http.MethodGet) {
			rctx.RouteMethod = http.MethodGet
		}

		next.ServeHTTP(res, req)
	})
}

// escapedRoutePath returns the path to route req by, escaped. That is the
// request's own, unless chi middleware such as middleware.StripSlashes, or a chi
// router this one is mounted on, has put another in the route context.
func escapedRoutePath(req *http.Request, rctx *chi.Context) string {
	switch {
	case rctx.RoutePath == "":
		return req.URL.EscapedPath()
	case req.URL.RawPath == "":
		// chi took it from URL.Path, so it is not escaped yet.
		return (&url.URL{Path: rctx.RoutePath}).EscapedPath()
	default:
		return rctx.RoutePath
	}
}

// serves reports whether there is a route under method for the path resolve
// chose.
func (b *Backend) serves(rctx *chi.Context, method string) bool {
	return b.mux.Match(chi.NewRouteContext(), method, rctx.RoutePath)
}

// refuse answers a request no route matched.
func (b *Backend) refuse(res http.ResponseWriter, req *http.Request) {
	rctx := chi.RouteContext(req.Context())
	b.methods.Refuse(res, req, func(method string) bool { return b.serves(rctx, method) })
}

// Use installs global middleware. It must be called before Handle (chi forbids
// adding middleware once routes are registered).
func (b *Backend) Use(middleware ...routing.Middleware) {
	b.mux.Use(httpmw.Convert(middleware...)...)
}

// Handle registers handler for method at pattern.
func (b *Backend) Handle(method, pattern string, handler http.Handler) {
	// Nothing can be added to the chain once there is a route, so this is where
	// resolve is certain to be last.
	b.routed.Do(func() { b.mux.Use(b.resolve) })

	b.mux.Method(method, pathvalues.CanonicalPattern(pattern), handler)
	b.methods.Add(method)
}

// PathValue returns the named chi URL parameter from the request, decoded.
//
// chi stores the segment it matched verbatim. resolve has it match on a canonical
// path, in which a separator inside a value is still escaped, so chi.URLParam on
// its own hands a handler "a%2Fb" where the caller wrote "a/b".
func (b *Backend) PathValue(req *http.Request, name string) string {
	return pathvalues.Decode(chi.URLParam(req, name))
}

// Handler returns the underlying chi mux.
func (b *Backend) Handler() http.Handler {
	return b.mux
}
