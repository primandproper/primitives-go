package httpmw

import (
	"net/http"

	"github.com/primandproper/primitives-go/v3/internal/clientaddr"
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
