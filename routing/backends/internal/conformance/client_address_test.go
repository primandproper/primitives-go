package conformance

import (
	"net/http"
	"net/http/httptest"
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

// TestBackend_ClientAddress builds each backend from configuration, so it also
// covers the setting reaching the backend.
func TestBackend_ClientAddress(T *testing.T) {
	T.Parallel()

	for _, provider := range []string{
		routingcfg.ProviderChi,
		routingcfg.ProviderStdlib,
		routingcfg.ProviderHTTPRouter,
		routingcfg.ProviderGin,
	} {
		T.Run(provider, func(t *testing.T) {
			t.Parallel()

			for _, tc := range clientAddressCases {
				t.Run(tc.name, func(t *testing.T) {
					t.Parallel()

					b, err := routingcfg.NewBackend(t.Context(), &routingcfg.Config{
						Provider:         provider,
						TrustedProxyHops: tc.hops,
						Chi:              &chi.Config{ServiceName: t.Name()},
						Stdlib:           &stdlib.Config{ServiceName: t.Name()},
						HTTPRouter:       &httprouter.Config{ServiceName: t.Name()},
						Gin:              &gin.Config{ServiceName: t.Name()},
					})
					must.NoError(t, err)

					var remoteAddr, key, peer string
					var keyErr error

					b.Handle(http.MethodGet, "/things", http.HandlerFunc(func(res http.ResponseWriter, req *http.Request) {
						remoteAddr = req.RemoteAddr
						key, keyErr = ratelimitinghttp.KeyByRemoteAddr()(req)
						peer = routing.PeerAddress(req.Context())
						res.WriteHeader(http.StatusNoContent)
					}))

					req := httptest.NewRequestWithContext(t.Context(), http.MethodGet, "/things", http.NoBody)
					req.RemoteAddr = peerAddress
					req.Header = tc.headers.Clone()

					rec := httptest.NewRecorder()
					b.Handler().ServeHTTP(rec, req)

					must.EqOp(t, http.StatusNoContent, rec.Code)
					must.NoError(t, keyErr)
					test.EqOp(t, tc.remoteAddr, remoteAddr)
					test.EqOp(t, tc.key, key)
					test.EqOp(t, peerAddress, peer)
				})
			}
		})
	}
}
