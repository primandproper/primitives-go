package requestsigning

import (
	"net/http"
	"testing"

	"github.com/shoenig/test"
	"github.com/shoenig/test/must"
)

func TestSigningPayloadV2(T *testing.T) {
	T.Parallel()

	// Pinned literally, for the reason v1's is: this is the wire contract, and
	// the first case is the one in the package doc.
	T.Run("renders the documented layout", func(t *testing.T) {
		t.Parallel()

		req, err := http.NewRequestWithContext(t.Context(), http.MethodPost,
			"https://API.example.com:443/accounts/1/credit?amount=5", http.NoBody)
		must.NoError(t, err)

		target, err := outboundTarget(req)
		must.NoError(t, err)

		test.EqOp(t,
			"v2\n1753900000\nPOST\napi.example.com\n/accounts/1/credit\namount=5\n"+
				"037c9214eef74cc3887f3a4f085b4e17d76280dafd273b0ee160c09c4ba1cfd4",
			string(signingPayloadV2(1753900000, target, []byte(`{"id":1}`))),
		)
	})

	T.Run("renders empty fields as empty lines", func(t *testing.T) {
		t.Parallel()

		test.EqOp(t,
			"v2\n1753900000\nGET\napi.example.com\n/\n\n"+
				"e3b0c44298fc1c149afbf4c8996fb92427ae41e4649b934ca495991b7852b855",
			string(signingPayloadV2(1753900000, requestTarget{method: "GET", host: "api.example.com", path: "/"}, nil)),
		)
	})
}

// The MAC a counterparty in another language can check itself against, computed
// with: printf '<material>' | openssl dgst -sha256 -hmac secret.
func TestKeyringSigner_KnownAnswer(T *testing.T) {
	T.Parallel()

	T.Run("standard", func(t *testing.T) {
		t.Parallel()

		signer, err := NewSigner(StaticKeyring(Keyring{Current: []byte("secret")}), WithClock(fixedClock(signingTime)))
		must.NoError(t, err)

		req, err := http.NewRequestWithContext(t.Context(), http.MethodGet, "https://api.example.com", http.NoBody)
		must.NoError(t, err)
		must.NoError(t, signer.SignRequest(t.Context(), req))

		test.EqOp(t, "v2,t=1753900000,s=beaa427a96ca5725a610265a903e630080b9465ace31bf9a75a859ff8492a51e", req.Header.Get(SignatureHeader))
	})
}

func TestCanonicalHost(T *testing.T) {
	T.Parallel()

	T.Run("standard", func(t *testing.T) {
		t.Parallel()

		for _, tc := range []struct{ host, scheme, want string }{
			{"Example.COM", schemeHTTPS, "example.com"},
			{"example.com:443", schemeHTTPS, "example.com"},
			{"example.com:80", schemeHTTPS, "example.com:80"},
			{"example.com:80", schemeHTTP, "example.com"},
			{"example.com:443", schemeHTTP, "example.com:443"},
			{"example.com:443", "HTTPS", "example.com"},
			{"example.com:", schemeHTTPS, "example.com"},
			{"example.com:8443", schemeHTTPS, "example.com:8443"},
			{"bücher.example:8443", schemeHTTPS, "xn--bcher-kva.example:8443"},
			{"[2001:DB8::1]", schemeHTTPS, "[2001:db8::1]"},
			{"[2001:db8::1]:443", schemeHTTPS, "[2001:db8::1]"},
			{"[fe80::1%en0]:8080", schemeHTTP, "[fe80::1]:8080"},
		} {
			got, err := canonicalHost(tc.host, defaultPort(tc.scheme))
			must.NoError(t, err)
			test.EqOp(t, tc.want, got, test.Sprint(tc.scheme+" "+tc.host))
		}
	})

	T.Run("refuses a host it cannot render", func(t *testing.T) {
		t.Parallel()

		for _, host := range []string{"", ":443", "\xff.example"} {
			_, err := canonicalHost(host, portHTTPS)
			test.Error(t, err, test.Sprintf("%q", host))
		}
	})
}

func TestNewRequestTarget(T *testing.T) {
	T.Parallel()

	T.Run("standard", func(t *testing.T) {
		t.Parallel()

		for _, tc := range []struct{ uri, path, query string }{
			{"/a/b?c=d", "/a/b", "c=d"},
			{"/a%2Fb/?c=%20", "/a%2Fb/", "c=%20"},
			{"//a//b", "//a//b", ""},
			{"/a?b?c", "/a", "b?c"},
			{"/a?", "/a", ""},
			{"/a?u=http://other/b", "/a", "u=http://other/b"},
			{"", "/", ""},
			{"*", "*", ""},
			// Absolute form, as a client sends it to a proxy.
			{"http://example.com/a?b=c", "/a", "b=c"},
			{"http://example.com?b=c", "/", "b=c"},
			{"http://example.com", "/", ""},
		} {
			target, err := newRequestTarget("post", "example.com", tc.uri)
			must.NoError(t, err)
			test.EqOp(t, requestTarget{method: "POST", host: "example.com", path: tc.path, query: tc.query}, target, test.Sprint(tc.uri))
		}
	})

	T.Run("an empty method is a GET", func(t *testing.T) {
		t.Parallel()

		target, err := newRequestTarget("", "example.com", "/")
		must.NoError(t, err)
		test.EqOp(t, http.MethodGet, target.method)
	})

	// Otherwise "/a\nb" with no query and "/a" with query "b\n" could render
	// the same bytes.
	T.Run("refuses a field holding a newline", func(t *testing.T) {
		t.Parallel()

		for _, uri := range []string{"/a\nb", "/a?b\nc"} {
			_, err := newRequestTarget(http.MethodGet, "example.com", uri)
			test.Error(t, err)
		}

		_, err := newRequestTarget("GET\nx", "example.com", "/")
		test.Error(t, err)
	})
}
