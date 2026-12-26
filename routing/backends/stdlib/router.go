// Package stdlib provides a routing.Backend built on the standard library's
// net/http.ServeMux. It adds no third-party router dependency: Go's mux already
// supports method-scoped patterns ("GET /users/{id}") and per-request path
// values, which is exactly the shape routing.Backend needs. The shared
// observability, recovery, CORS, and OpenTelemetry middleware stack is applied
// around the mux, matching the chi backend's behavior.
//
// ServeMux also redirects, and treats a pattern ending in a slash as a prefix.
// Neither is what the other backends do, so a pattern here matches exactly and
// dispatch answers what no pattern matched.
//
// One difference is left: ServeMux does not match "{name}" to a segment that is
// only an escaped slash, so "/things/%2F" is a 404 here.
package stdlib

import (
	"net/http"
	"net/url"
	"regexp"
	"strings"
	"sync"
	"sync/atomic"

	"github.com/primandproper/primitives-go/v3/observability"
	"github.com/primandproper/primitives-go/v3/observability/logging"
	"github.com/primandproper/primitives-go/v3/observability/metrics"
	"github.com/primandproper/primitives-go/v3/observability/tracing"
	"github.com/primandproper/primitives-go/v3/routing"
	"github.com/primandproper/primitives-go/v3/routing/backends/internal/httpmw"
)

var _ routing.Backend = (*Backend)(nil)

// Backend is a net/http.ServeMux implementation of routing.Backend. Global
// middleware is composed around the mux lazily in Handler; because the mux is
// wrapped by reference, routes registered after the first Handler call are still
// served.
//
// It is exported, and returned by NewBackend, so a caller who has chosen the
// standard library mux can depend on that choice rather than on the seam every
// router backend shares.
type Backend struct {
	built     http.Handler
	mux       *http.ServeMux
	catchAlls *http.ServeMux // the catch-all routes again; see match.
	standard  []func(http.Handler) http.Handler
	user      []func(http.Handler) http.Handler
	methods   httpmw.Methods
	once      sync.Once
	sealed    atomic.Bool
}

// NewBackend constructs a net/http-backed routing.Backend with the standard
// middleware and OpenTelemetry stack installed. Pass it to routing.New.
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
		mux:       http.NewServeMux(),
		catchAlls: http.NewServeMux(),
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
// any time before Handler; unlike chi, this backend imposes no ordering
// constraint relative to Handle.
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

// route marks a handler registered through Handle, so that dispatch can tell it
// from the redirect and error handlers ServeMux makes up.
type route struct{ http.Handler }

// catchAllRE matches the "{name...}" that ends a catch-all pattern.
var catchAllRE = regexp.MustCompile(`\{([^{}/]+)\.{3}\}$`)

// catchAllRest names the wildcard Handle adds to a catch-all pattern.
const catchAllRest = "routing_catch_all_rest"

// Handle registers handler for method at pattern, using net/http's native
// "METHOD /path/{name}" pattern syntax. A pattern ending in a slash matches only
// that path; "/path/{rest...}" matches everything beneath it.
func (b *Backend) Handle(method, pattern string, handler http.Handler) {
	if strings.HasSuffix(pattern, "/") {
		pattern += "{$}"
	}

	pattern = method + " " + pattern

	b.mux.Handle(pattern, route{handler})
	b.methods.Add(method)

	if name := catchAllRE.FindStringSubmatch(pattern); name != nil {
		split := catchAllRE.ReplaceAllString(pattern, "{$1}/{"+catchAllRest+"...}")
		b.catchAlls.Handle(split, route{rejoined(pattern, name[1], handler)})
	}
}

// rejoined adapts handler to being served by catchAlls. It undoes what slashed
// did to the path and what Handle did to the pattern, so handler sees the request
// that mux would have given it.
func rejoined(pattern, name string, handler http.Handler) http.Handler {
	return http.HandlerFunc(func(res http.ResponseWriter, req *http.Request) {
		value := req.PathValue(name) + "/" + req.PathValue(catchAllRest)
		req.SetPathValue(name, strings.TrimSuffix(value, "/"))
		req.Pattern = pattern

		original := *req.URL
		original.Path = strings.TrimSuffix(original.Path, "/")
		original.RawPath = strings.TrimSuffix(original.RawPath, "/")
		req.URL = &original

		handler.ServeHTTP(res, req)
	})
}

// slashed returns a copy of req with a slash added to its path.
func slashed(req *http.Request) *http.Request {
	out := new(http.Request)
	*out = *req
	out.URL = new(url.URL)
	*out.URL = *req.URL

	out.URL.Path += "/"
	if out.URL.RawPath != "" {
		out.URL.RawPath += "/"
	}

	return out
}

// match returns the mux with a registered route for req, and the request to give
// it, or a nil mux when there is no route.
//
// ServeMux would sooner redirect "/docs" to a registered "/docs/" than serve it
// from "/{path...}", and has no setting for that. It never redirects a path that
// ends in a slash, so catchAlls holds each "/docs/{rest...}" as
// "/docs/{rest}/{more...}" and is asked for the path with a slash added. "/docs/"
// then matches what "/docs" should: "/{path...}", but not "/docs/{rest...}",
// which needs something beneath it.
func (b *Backend) match(req *http.Request) (*http.ServeMux, *http.Request) {
	if hasRoute(b.mux, req) {
		return b.mux, req
	}

	if !strings.HasSuffix(req.URL.EscapedPath(), "/") {
		if lookup := slashed(req); hasRoute(b.catchAlls, lookup) {
			return b.catchAlls, lookup
		}
	}

	return nil, nil
}

// hasRoute reports whether a registered route, rather than a redirect to one,
// matches req in mux.
func hasRoute(mux *http.ServeMux, req *http.Request) bool {
	handler, _ := mux.Handler(req)
	_, ok := handler.(route)

	return ok
}

// dispatch serves the route matching a request, or answers that there is none.
func (b *Backend) dispatch(res http.ResponseWriter, req *http.Request) {
	req = httpmw.Rooted(req)

	if mux, matched := b.match(req); mux != nil {
		mux.ServeHTTP(res, matched)

		return
	}

	b.methods.Refuse(res, req, func(method string) bool {
		probe := *req
		probe.Method = method

		mux, _ := b.match(&probe)

		return mux != nil
	})
}

// PathValue returns the named path parameter, resolved by the ServeMux from the
// matched pattern.
func (b *Backend) PathValue(req *http.Request, name string) string {
	return req.PathValue(name)
}

// Handler returns the composed http.Handler: the standard middleware stack and
// any user middleware wrapped around the mux.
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
