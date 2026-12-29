package httpmw

import (
	"net/http"

	"github.com/primandproper/primitives-go/v3/internal/clientaddr"

	"go.opentelemetry.io/otel/attribute"
	"go.opentelemetry.io/otel/trace"
)

// ClientAddress builds a middleware that settles which address a request came
// from. The connection's peer address is always stored for routing.PeerAddress.
//
// With trustedProxyHops above 0, RemoteAddr becomes the address that many
// entries from the right of X-Forwarded-For, with no port. Otherwise, or when
// that entry is missing or not an address, RemoteAddr stays the peer address.
// X-Real-IP and True-Client-IP are never read.
func ClientAddress(trustedProxyHops int) func(http.Handler) http.Handler {
	return func(next http.Handler) http.Handler {
		return http.HandlerFunc(func(res http.ResponseWriter, req *http.Request) {
			// WithContext copies the request, so the caller's RemoteAddr is untouched.
			req = req.WithContext(clientaddr.WithPeer(req.Context(), req.RemoteAddr))

			if addr, ok := clientaddr.FromForwardedFor(req, trustedProxyHops); ok {
				req.RemoteAddr = addr
			}

			next.ServeHTTP(res, req)
		})
	}
}

// SpanClientAddress builds a middleware that sets key on the current span to the
// request's RemoteAddr, without its port. It goes directly inside the
// OpenTelemetry step, and after ClientAddress.
//
// The instrumentation libraries fill that attribute from the leftmost
// X-Forwarded-For entry, which the client writes, and have no option to change
// it. A sampler still sees their value, because it runs when the span starts.
func SpanClientAddress(key attribute.Key) func(http.Handler) http.Handler {
	return func(next http.Handler) http.Handler {
		return http.HandlerFunc(func(res http.ResponseWriter, req *http.Request) {
			trace.SpanFromContext(req.Context()).SetAttributes(key.String(clientaddr.Host(req.RemoteAddr)))

			next.ServeHTTP(res, req)
		})
	}
}
