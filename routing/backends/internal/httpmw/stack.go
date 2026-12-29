package httpmw

import (
	"net/http"
	"net/url"
	"slices"
	"time"

	"github.com/primandproper/primitives-go/v3/internal/requesttimeout"
	"github.com/primandproper/primitives-go/v3/observability"
	"github.com/primandproper/primitives-go/v3/observability/tracing"
	"github.com/primandproper/primitives-go/v3/routing"

	"github.com/go-chi/cors"
	"go.opentelemetry.io/contrib/instrumentation/net/http/otelhttp"
	"go.opentelemetry.io/otel/metric"
	semconv "go.opentelemetry.io/otel/semconv/v1.41.0"
)

// StackConfig carries the configuration the shared middleware stack needs. Each
// backend maps its own Config onto this so the stack stays backend-agnostic.
type StackConfig struct {
	TracerProvider         tracing.Provider
	MeterProvider          metric.MeterProvider
	SecurityHeaders        *routing.SecurityHeaders
	ServiceName            string
	ValidDomains           []string
	RequestTimeout         time.Duration
	TrustedProxyHops       int
	EnableCORSForLocalhost bool
	SilenceRouteLogging    bool
}

// Standard returns the ordered middleware the stdlib, httprouter and gin
// backends install around their mux: security headers first (so every response
// has them), request ID and client address (so logs and spans see them), then
// recovery, OpenTelemetry tracing/metrics, request logging, a request timeout,
// CORS, and ExactPath. The slice is ordered outermost-first for Chain.
//
// The chi backend builds the same order itself, because otelMiddleware below is
// otelchi there.
func Standard(o11y observability.Observer, cfg *StackConfig) []func(http.Handler) http.Handler {
	return []func(http.Handler) http.Handler{
		SecurityHeaders(cfg.SecurityHeaders),
		// AssignRequestID and ClientAddress must run before the observability
		// middleware so that logs and spans see the request ID and the client address.
		AssignRequestID,
		ClientAddress(cfg.TrustedProxyHops),
		Recovery(o11y),
		otelMiddleware(cfg),
		Logging(o11y, cfg.SilenceRouteLogging),
		requesttimeout.Limit(cfg.RequestTimeout),
		CORS(o11y, cfg.ValidDomains, cfg.EnableCORSForLocalhost),
		ExactPath,
	}
}

// SecurityHeaders builds the middleware that sets headers, or one that does
// nothing when headers is nil.
func SecurityHeaders(headers *routing.SecurityHeaders) func(http.Handler) http.Handler {
	if headers == nil {
		return func(next http.Handler) http.Handler { return next }
	}

	return headers.Middleware()
}

// otelMiddleware wraps a handler with otelhttp so requests are traced and the
// standard HTTP server metrics (duration, in-flight, response size) are
// recorded. Health checks are skipped to avoid probe noise. The span name is
// the HTTP method; per-route naming would require route information the generic
// otelhttp wrapper does not have. The span's client address is corrected by
// SpanClientAddress.
func otelMiddleware(cfg *StackConfig) func(http.Handler) http.Handler {
	return func(next http.Handler) http.Handler {
		return otelhttp.NewHandler(
			SpanClientAddress(semconv.ClientAddressKey)(next),
			cfg.ServiceName,
			otelhttp.WithTracerProvider(tracing.EnsureTracerProvider(cfg.TracerProvider)),
			otelhttp.WithMeterProvider(cfg.MeterProvider),
			otelhttp.WithFilter(func(r *http.Request) bool {
				// Skip tracing for probes and the other operational endpoints, to
				// avoid noise from load balancers, K8s probes and scrapers.
				return !IsUntraced(r.URL.Path)
			}),
			otelhttp.WithSpanNameFormatter(func(_ string, r *http.Request) string {
				return r.Method
			}),
		)
	}
}

// CORS builds the shared CORS middleware. Credentialed requests are allowed, so
// non-localhost origins must be https and their host must be in validDomains;
// localhost may use http when enableLocalhost is set.
func CORS(o11y observability.Observer, validDomains []string, enableLocalhost bool) func(http.Handler) http.Handler {
	return cors.New(cors.Options{
		AllowOriginFunc: func(_ *http.Request, origin string) bool {
			u, err := url.Parse(origin)
			if err != nil {
				return false
			}

			host := u.Hostname()
			isLocalhost := host == "localhost" || host == "127.0.0.1"
			allowedHost := slices.Contains(validDomains, host) || (enableLocalhost && isLocalhost)

			// Since credentials are allowed, require https for non-localhost origins so
			// credentialed requests aren't accepted from a plaintext origin on the same
			// hostname.
			secureScheme := u.Scheme == "https" || (isLocalhost && u.Scheme == "http")

			result := allowedHost && secureScheme
			o11y.Logger().WithValue("origin", origin).WithValue("result", result).Debug("CORS origin check")

			return result
		},
		AllowedMethods: []string{
			http.MethodGet,
			// A GET route serves HEAD.
			http.MethodHead,
			http.MethodPost,
			http.MethodPatch,
			http.MethodPut,
			http.MethodDelete,
			http.MethodOptions,
		},
		AllowedHeaders: []string{"*"},
		// nil, not []string{""}, which emitted an empty Access-Control-Expose-Headers.
		ExposedHeaders:   nil,
		AllowCredentials: true,
		MaxAge:           MaxCORSAge,
	}).Handler
}
