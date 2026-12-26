// Package httprouter provides a routing.Backend built on
// julienschmidt/httprouter, a fast radix-tree router. httprouter uses ":name"
// path parameters, so the "/users/{id}" patterns the routing layer produces are
// rewritten to "/users/:id" at registration; path values are read back from the
// request context httprouter populates. httprouter matches on the decoded
// request path and offers no way to change that, so this backend takes its route
// lookup and answers the request itself — see dispatch. The shared
// observability, recovery, CORS, and OpenTelemetry middleware stack is applied
// around it, matching the chi backend's behavior.
package httprouter

import (
	"net/http"
	"sync"
	"sync/atomic"

	"github.com/primandproper/primitives-go/v3/observability"
	"github.com/primandproper/primitives-go/v3/observability/logging"
	"github.com/primandproper/primitives-go/v3/observability/metrics"
	"github.com/primandproper/primitives-go/v3/observability/tracing"
	"github.com/primandproper/primitives-go/v3/routing"
	"github.com/primandproper/primitives-go/v3/routing/backends/internal/httpmw"
	"github.com/primandproper/primitives-go/v3/routing/backends/internal/pathvalues"

	hr "github.com/julienschmidt/httprouter"
)

var _ routing.Backend = (*Backend)(nil)

// Backend is a julienschmidt/httprouter implementation of routing.Backend.
// Global middleware is composed around the router lazily in Handler; because the
// router is wrapped by reference, routes registered after the first Handler call
// are still served.
//
// It is exported, and returned by NewBackend, so a caller who has chosen
// httprouter can depend on that choice rather than on the seam every router
// backend shares.
type Backend struct {
	built    http.Handler
	router   *hr.Router
	standard []func(http.Handler) http.Handler
	user     []func(http.Handler) http.Handler
	methods  httpmw.Methods
	once     sync.Once
	sealed   atomic.Bool
}

// NewBackend constructs an httprouter-backed routing.Backend with the standard
// middleware and OpenTelemetry stack installed. Pass it to routing.New. Panics
// in handlers propagate to the shared recovery middleware, so no httprouter
// PanicHandler is installed.
func NewBackend(cfg *Config, opts ...Option) *Backend {
	// A nil config is the zero config, not a panic. The config subpackage
	// dispatches on Provider and hands whichever sub-config happens to be set —
	// which is nil unless the deployment filled that provider's section in, so
	// every backend here got one on a perfectly ordinary configuration.
	if cfg == nil {
		cfg = &Config{}
	}

	o := newOptions(opts)
	tracerProvider := tracing.EnsureTracerProvider(o.tracerProvider)
	o11y := observability.NewObserver("router", logging.EnsureLogger(o.logger), tracerProvider)

	return &Backend{
		router: hr.New(),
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
// placeholders to httprouter's ":name" form.
func (b *Backend) Handle(method, pattern string, handler http.Handler) {
	b.router.Handler(method, httpmw.ColonParams(pattern), handler)
	b.methods.Add(method)
}

// PathValue returns the named path parameter from the httprouter params stored
// on the request context, decoded. dispatch matches on httpmw.ColonPath, so what
// was captured is an escaped segment.
func (b *Backend) PathValue(req *http.Request, name string) string {
	return pathvalues.Decode(hr.ParamsFromContext(req.Context()).ByName(name))
}

// dispatch serves the route matching a request, or answers that there is none.
//
// It matches on httpmw.ColonPath, so a percent-escaped separator stays inside its
// segment rather than splitting it, and other escaping makes no difference. httprouter's own ServeHTTP reads
// URL.Path — already decoded — and has no raw-path setting of any kind. It is
// not used at all, which also leaves out its redirects and its OPTIONS replies.
func (b *Backend) dispatch(res http.ResponseWriter, req *http.Request) {
	req = httpmw.Rooted(req)
	path := httpmw.ColonPath(req)

	handle, params, _ := b.router.Lookup(req.Method, path)
	if handle == nil && req.Method == http.MethodHead {
		// The handler still sees a HEAD request, and net/http discards the body
		// it writes.
		handle, params, _ = b.router.Lookup(http.MethodGet, path)
	}

	if handle != nil {
		handle(res, req, params)

		return
	}

	b.methods.Refuse(res, req, func(method string) bool {
		found, _, _ := b.router.Lookup(method, path)

		return found != nil
	})
}

// Handler returns the composed http.Handler: the standard middleware stack and
// any user middleware wrapped around the router.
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
