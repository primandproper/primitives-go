package conformance

import (
	"net/http"
	"net/http/httptest"
	"strings"
	"testing"

	ratelimitinghttp "github.com/primandproper/primitives-go/v3/ratelimiting/http"
	"github.com/primandproper/primitives-go/v3/routing"
	"github.com/primandproper/primitives-go/v3/routing/backends/chi"
	"github.com/primandproper/primitives-go/v3/routing/backends/gin"
	"github.com/primandproper/primitives-go/v3/routing/backends/httprouter"
	"github.com/primandproper/primitives-go/v3/routing/backends/stdlib"
	routingcfg "github.com/primandproper/primitives-go/v3/routing/config"

	"github.com/shoenig/test"
	"github.com/shoenig/test/must"
	"go.opentelemetry.io/otel/attribute"
	sdktrace "go.opentelemetry.io/otel/sdk/trace"
	"go.opentelemetry.io/otel/sdk/trace/tracetest"
	"go.opentelemetry.io/otel/trace"
)

const peerAddress = "203.0.113.9:4711"

var clientAddressCases = []struct {
	headers    http.Header
	name       string
	remoteAddr string
	key        string
	hops       int
}{
	{
		name:       "forwarding headers are ignored by default",
		headers:    http.Header{"X-Real-Ip": {"6.6.6.6"}, "True-Client-Ip": {"6.6.6.6"}, "X-Forwarded-For": {"6.6.6.6"}},
		remoteAddr: peerAddress,
		key:        "ip:203.0.113.9",
	},
	{
		name:       "one trusted hop reads the last entry, not the forged first one",
		hops:       1,
		headers:    http.Header{"X-Forwarded-For": {"6.6.6.6, 198.51.100.7"}},
		remoteAddr: "198.51.100.7",
		key:        "ip:198.51.100.7",
	},
	{
		name:       "two trusted hops read the second entry from the right",
		hops:       2,
		headers:    http.Header{"X-Forwarded-For": {"6.6.6.6, 198.51.100.7, 192.0.2.1"}},
		remoteAddr: "198.51.100.7",
		key:        "ip:198.51.100.7",
	},
	{
		name:       "a header with fewer entries than hops is ignored",
		hops:       2,
		headers:    http.Header{"X-Forwarded-For": {"6.6.6.6"}},
		remoteAddr: peerAddress,
		key:        "ip:203.0.113.9",
	},
	{
		name:       "X-Real-IP and True-Client-IP are ignored behind a trusted hop",
		hops:       1,
		headers:    http.Header{"X-Real-Ip": {"6.6.6.6"}, "True-Client-Ip": {"6.6.6.6"}},
		remoteAddr: peerAddress,
		key:        "ip:203.0.113.9",
	},
}

// serverSpanValues returns every value of key on the recorded server spans.
func serverSpanValues(recorder *tracetest.SpanRecorder, key attribute.Key) []string {
	var values []string

	for _, span := range recorder.Ended() {
		if span.SpanKind() != trace.SpanKindServer {
			continue
		}

		attrs := span.Attributes()
		for i := range attrs {
			if attrs[i].Key == key {
				values = append(values, attrs[i].Value.AsString())
			}
		}
	}

	return values
}

// TestBackend_ClientAddress builds each backend from configuration, so it also
// covers the setting reaching the backend.
func TestBackend_ClientAddress(T *testing.T) {
	T.Parallel()

	// The value is the span attribute the backend's instrumentation records the
	// client address under.
	for provider, spanKey := range map[string]attribute.Key{
		routingcfg.ProviderChi:        "http.client_ip",
		routingcfg.ProviderStdlib:     "client.address",
		routingcfg.ProviderHTTPRouter: "client.address",
		routingcfg.ProviderGin:        "client.address",
	} {
		T.Run(provider, func(t *testing.T) {
			t.Parallel()

			for _, tc := range clientAddressCases {
				t.Run(tc.name, func(t *testing.T) {
					t.Parallel()

					recorder := tracetest.NewSpanRecorder()
					tracerProvider := sdktrace.NewTracerProvider(sdktrace.WithSpanProcessor(recorder))

					b, err := routingcfg.NewBackend(t.Context(), &routingcfg.Config{
						Provider:         provider,
						TrustedProxyHops: tc.hops,
						Chi:              &chi.Config{ServiceName: t.Name()},
						Stdlib:           &stdlib.Config{ServiceName: t.Name()},
						HTTPRouter:       &httprouter.Config{ServiceName: t.Name()},
						Gin:              &gin.Config{ServiceName: t.Name()},
					}, routingcfg.WithTracerProvider(tracerProvider))
					must.NoError(t, err)

					var remoteAddr, key, peer string
					var keyErr error

					b.Handle(http.MethodGet, "/things", http.HandlerFunc(func(res http.ResponseWriter, req *http.Request) {
						remoteAddr = req.RemoteAddr
						key, keyErr = ratelimitinghttp.KeyByRemoteAddr()(req)
						peer = routing.PeerAddress(req.Context())
						res.WriteHeader(http.StatusNoContent)
					}))

					// otelchi takes its provider from the span already in the context.
					ctx, parent := tracerProvider.Tracer(t.Name()).Start(t.Context(), "parent")
					defer parent.End()

					req := httptest.NewRequestWithContext(ctx, http.MethodGet, "/things", http.NoBody)
					req.RemoteAddr = peerAddress
					req.Header = tc.headers.Clone()

					rec := httptest.NewRecorder()
					b.Handler().ServeHTTP(rec, req)

					must.EqOp(t, http.StatusNoContent, rec.Code)
					must.NoError(t, keyErr)
					test.EqOp(t, tc.remoteAddr, remoteAddr)
					test.EqOp(t, tc.key, key)
					test.EqOp(t, peerAddress, peer)
					test.Eq(t, []string{strings.TrimPrefix(tc.key, "ip:")}, serverSpanValues(recorder, spanKey))
				})
			}
		})
	}
}
