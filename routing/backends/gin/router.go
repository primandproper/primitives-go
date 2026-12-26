// Package gin provides a routing.Backend built on gin-gonic/gin. gin uses
// ":name" path parameters, so the "/users/{id}" patterns the routing layer
// produces are rewritten to "/users/:id" at registration. gin keeps path
// parameters on its own *gin.Context rather than the request context, so this
// backend copies them onto the request context where PathValue can read them.
// The engine is given httpmw.ColonPath to match on, so a percent-escaped path
// value survives the round trip; PathValue decodes it. The shared observability, recovery, CORS, and
// OpenTelemetry middleware stack is applied around the engine, matching the chi
// backend's behavior; gin's own logger and recovery middleware are intentionally
// not installed. gin only matches routes: see match and dispatch.
package gin

import (
	"context"
	"net/http"
	"net/url"
	"slices"
	"strings"
	"sync"
	"sync/atomic"

	"github.com/primandproper/primitives-go/v3/observability"
	"github.com/primandproper/primitives-go/v3/observability/logging"
	"github.com/primandproper/primitives-go/v3/observability/metrics"
	"github.com/primandproper/primitives-go/v3/observability/tracing"
	"github.com/primandproper/primitives-go/v3/routing"
	"github.com/primandproper/primitives-go/v3/routing/backends/internal/httpmw"
	"github.com/primandproper/primitives-go/v3/routing/backends/internal/pathvalues"

	"github.com/gin-gonic/gin"
)

var _ routing.Backend = (*Backend)(nil)

// paramsCtxKey is the private context key under which the gin path parameters
// are stored so PathValue can retrieve them from a bare *http.Request.
type paramsCtxKey struct{}

// matchCtxKey is the private context key under which match hands a route the
// *routeMatch to fill in.
type matchCtxKey struct{}

// routeMatch is the route an engine found for a request. order is its precedence.
type routeMatch struct {
	handler http.Handler
	order   string
	params  gin.Params
}

// Backend is a gin-gonic/gin implementation of routing.Backend. Global
// middleware is composed around the engines lazily in Handler; because they are
// looked up for each request, routes registered after the first Handler call are
// still served.
//
// It is exported, and returned by NewBackend, so a caller who has chosen gin can
// depend on that choice rather than on the seam every router backend shares.
type Backend struct {
	built    http.Handler
	engines  map[pathShape]*gin.Engine // see match.
	standard []func(http.Handler) http.Handler
	user     []func(http.Handler) http.Handler
	methods  httpmw.Methods
	once     sync.Once
	sealed   atomic.Bool
}

// NewBackend constructs a gin-backed routing.Backend with the standard
// middleware and OpenTelemetry stack installed. Pass it to routing.New.
//
// It sets gin to release mode, a process-global setting, to silence gin's
// debug-mode route logging; the platform logging middleware provides request
// logs instead.
func NewBackend(cfg *Config, opts ...Option) *Backend {
	// A nil config is the zero config, not a panic. The config subpackage
	// dispatches on Provider and hands whichever sub-config happens to be set —
	// which is nil unless the deployment filled that provider's section in, so
	// every backend here got one on a perfectly ordinary configuration.
	if cfg == nil {
		cfg = &Config{}
	}

	gin.SetMode(gin.ReleaseMode)

	o := newOptions(opts)
	tracerProvider := tracing.EnsureTracerProvider(o.tracerProvider)
	o11y := observability.NewObserver("router", logging.EnsureLogger(o.logger), tracerProvider)

	return &Backend{
		engines: map[pathShape]*gin.Engine{},
		standard: httpmw.Standard(o11y, &httpmw.StackConfig{
			TracerProvider:         tracerProvider,
			MeterProvider:          metrics.EnsureMetricsProvider(o.metricsProvider).MeterProvider(),
			ServiceName:            cfg.ServiceName,
			ValidDomains:           cfg.ValidDomains,
			SecurityHeaders:        o.securityHeaders,
			RequestTimeout:         o.requestTimeout,
			TrustedProxyHops:       o.trustedProxyHops,
			EnableCORSForLocalhost: cfg.EnableCORSForLocalhost,
			SilenceRouteLogging:    cfg.SilenceRouteLogging,
		}),
	}
}

// newEngine returns a gin engine that only matches routes.
func newEngine() *gin.Engine {
	// gin.New, not gin.Default: recovery and logging come from the shared stack.
	engine := gin.New()

	// The engine matches on URL.Path, its default, and lookup puts the path there. UseEscapedPath would escape it again.

	// A path with a slash added or missing is a different path.
	engine.RedirectTrailingSlash = false

	return engine
}

// Use installs global middleware, applied to every route. It may be called at
// any time before Handler.
// Use appends middleware to the chain.
//
// It must be called before Handler(). The chain is composed once, on the first
// Handler() call, so middleware added afterwards was silently dropped — the
// server ran without the authentication or rate limiting the caller believed it
// had registered. That is now a panic: a middleware that does not run is not a
// condition a process should serve traffic in.
func (b *Backend) Use(middleware ...routing.Middleware) {
	if b.sealed.Load() {
		panic("routing: Use called after Handler; middleware must be registered before the handler is built")
	}

	b.user = append(b.user, httpmw.Convert(middleware...)...)
}

// Handle registers handler for method at pattern, rewriting the "{name}"
// placeholders to gin's ":name" form. What the engine is given only reports that
// it matched; dispatch runs the handler.
func (b *Backend) Handle(method, pattern string, handler http.Handler) {
	path := httpmw.ColonParams(pattern)
	order := precedence(path)

	shape := catchAll
	if !strings.Contains(path, "*") {
		shape, path = shapeOf(path)
	}

	engine, ok := b.engines[shape]
	if !ok {
		engine = newEngine()
		b.engines[shape] = engine
	}

	engine.Handle(method, path, func(c *gin.Context) {
		if found, isMatch := c.Request.Context().Value(matchCtxKey{}).(*routeMatch); isMatch {
			// Cloned, because the engine reuses the slice for the next request.
			found.handler, found.params, found.order = handler, slices.Clone(c.Params), order
		}
	})
	b.methods.Add(method)
}

// pathShape is what a path and a pattern without a catch-all must have in common
// for one to match the other: the number of segments, negated when a slash
// follows them. The root has one segment, which is empty.
type pathShape int

// catchAll is the shape under which patterns with a catch-all are kept, as they
// match paths of many. No path has it.
const catchAll pathShape = 0

// shapeOf returns the shape of path, and path without its trailing slash.
func shapeOf(path string) (shape pathShape, unslashed string) {
	if path == "/" {
		return 1, path
	}

	unslashed, slashed := strings.CutSuffix(path, "/")

	shape = pathShape(strings.Count(unslashed, "/"))
	if slashed {
		shape = -shape
	}

	return shape, unslashed
}

// precedence returns a string that sorts a pattern before the ones it is
// preferred to: from the left, fixed text, then a parameter, then a catch-all.
func precedence(path string) string {
	var out strings.Builder

	for segment := range strings.SplitSeq(path, "/") {
		switch {
		case strings.Contains(segment, "*"):
			out.WriteByte('2')
		case strings.Contains(segment, ":"):
			out.WriteByte('1')
		default:
			out.WriteByte('0')
		}
	}

	return out.String()
}

// match returns the route for the request's path under method, and whether there
// is one.
//
// There is an engine for each shape of path, because gin's tree can miss a route
// when it also holds a longer or shorter one. It does not go back to try a
// parameter once it has followed fixed text to where only a slash is missing
// ("/users/me/" hides "/users/{id}" from "/users/me"), or to a parameter that
// ends too soon ("/a/{x}" hides "/{x}/b/c" from "/a/b/c").
func (b *Backend) match(req *http.Request, method string) (routeMatch, bool) {
	path := httpmw.ColonPath(req)
	shape, unslashed := shapeOf(path)

	found := lookup(b.engines[shape], req, method, unslashed)
	if wide := lookup(b.engines[catchAll], req, method, path); wide.handler != nil &&
		(found.handler == nil || wide.order < found.order) {
		found = wide
	}

	return found, found.handler != nil
}

// lookup asks engine, which may be nil, for a route. gin has no lookup of its
// own, so the engine is sent the request and Handle's wrapper reports what it
// reached.
func lookup(engine *gin.Engine, req *http.Request, method, path string) routeMatch {
	var found routeMatch

	if engine == nil {
		return found
	}

	probe := req.WithContext(context.WithValue(req.Context(), matchCtxKey{}, &found))
	probe.Method = method
	probe.URL = &url.URL{Path: path}
	engine.ServeHTTP(discardResponse{}, probe)

	return found
}

// dispatch serves the route matching a request, or answers that there is none.
//
// The engine only does the matching. Left to run the handler, it would send a
// 200 as soon as one returned without writing, ahead of the timeout middleware's
// 504. Its HandleMethodNotAllowed is not used either, because the Allow header
// can name a method the path has no route for: gin carries tree state over from
// one method's lookup to the next.
func (b *Backend) dispatch(res http.ResponseWriter, req *http.Request) {
	req = httpmw.Rooted(req)

	found, ok := b.match(req, req.Method)
	if !ok && req.Method == http.MethodHead {
		// The handler still sees a HEAD request, and net/http discards the body
		// it writes.
		found, ok = b.match(req, http.MethodGet)
	}

	if !ok {
		b.methods.Refuse(res, req, func(method string) bool {
			_, served := b.match(req, method)

			return served
		})

		return
	}

	if len(found.params) > 0 {
		req = req.WithContext(context.WithValue(req.Context(), paramsCtxKey{}, found.params))
	}

	found.handler.ServeHTTP(res, req)
}

// discardResponse is the http.ResponseWriter the engine is given to match with.
type discardResponse struct{}

func (discardResponse) Header() http.Header         { return http.Header{} }
func (discardResponse) Write(p []byte) (int, error) { return len(p), nil }
func (discardResponse) WriteHeader(int)             {}

// PathValue returns the named path parameter from the gin params stashed on the
// request context by dispatch, decoded. The engine matches on httpmw.ColonPath, so
// what it captured is an escaped segment.
func (b *Backend) PathValue(req *http.Request, name string) string {
	if params, ok := req.Context().Value(paramsCtxKey{}).(gin.Params); ok {
		return pathvalues.Decode(params.ByName(name))
	}

	return ""
}

// Handler returns the composed http.Handler: the standard middleware stack and
// any user middleware wrapped around the gin engine.
func (b *Backend) Handler() http.Handler {
	b.sealed.Store(true)

	b.once.Do(func() {
		all := make([]func(http.Handler) http.Handler, 0, len(b.standard)+len(b.user))
		all = append(all, b.standard...)
		all = append(all, b.user...)
		b.built = httpmw.Chain(http.HandlerFunc(b.dispatch), all...)
	})

	return b.built
}
