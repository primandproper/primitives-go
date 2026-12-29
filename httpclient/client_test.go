package httpclient

import (
	"crypto/tls"
	"io"
	"net/http"
	"net/http/httptest"
	"strings"
	"sync/atomic"
	"testing"
	"time"

	"github.com/shoenig/test"
	"github.com/shoenig/test/must"
)

// stubRoundTripper is a RoundTripper that records nothing and returns nothing; it
// exists to assert that WithTransport is honored.
type stubRoundTripper struct{}

func (stubRoundTripper) RoundTrip(*http.Request) (*http.Response, error) { return nil, nil }

func TestNewHTTPClient(T *testing.T) {
	T.Parallel()

	T.Run("with no options uses defaults", func(t *testing.T) {
		t.Parallel()

		client := newClient(t)
		must.NotNil(t, client)
		test.EqOp(t, defaultTimeout, client.Timeout)

		transport, ok := client.Transport.(*http.Transport)
		must.True(t, ok)
		test.EqOp(t, defaultMaxIdleConns, transport.MaxIdleConns)
		test.EqOp(t, defaultMaxIdleConnsPerHost, transport.MaxIdleConnsPerHost)
	})

	T.Run("with tracing enabled", func(t *testing.T) {
		t.Parallel()

		client := newClient(t, WithTimeout(2*time.Second), WithTracing(true))
		must.NotNil(t, client)
		test.EqOp(t, 2*time.Second, client.Timeout)
		must.NotNil(t, client.Transport)

		_, ok := client.Transport.(*http.Transport)
		test.False(t, ok)
	})

	T.Run("with tracing disabled", func(t *testing.T) {
		t.Parallel()

		client := newClient(t, WithTimeout(3*time.Second), WithTracing(false))
		must.NotNil(t, client)
		test.EqOp(t, 3*time.Second, client.Timeout)

		_, ok := client.Transport.(*http.Transport)
		test.True(t, ok)
	})

	T.Run("applies connection pool options", func(t *testing.T) {
		t.Parallel()

		client := newClient(t,
			WithTimeout(time.Second),
			WithMaxIdleConns(42),
			WithMaxIdleConnsPerHost(21),
		)
		must.NotNil(t, client)

		transport, ok := client.Transport.(*http.Transport)
		must.True(t, ok)
		test.EqOp(t, 42, transport.MaxIdleConns)
		test.EqOp(t, 21, transport.MaxIdleConnsPerHost)
	})

	T.Run("ignores non-positive option values", func(t *testing.T) {
		t.Parallel()

		client := newClient(t,
			WithTimeout(0),
			WithMaxIdleConns(0),
			WithMaxIdleConnsPerHost(-1),
			WithTransport(nil),
		)
		must.NotNil(t, client)
		test.EqOp(t, defaultTimeout, client.Timeout)

		transport, ok := client.Transport.(*http.Transport)
		must.True(t, ok)
		test.EqOp(t, defaultMaxIdleConns, transport.MaxIdleConns)
		test.EqOp(t, defaultMaxIdleConnsPerHost, transport.MaxIdleConnsPerHost)
	})

	T.Run("later options override earlier ones", func(t *testing.T) {
		t.Parallel()

		client := newClient(t, WithTimeout(time.Second), WithTimeout(5*time.Second))
		must.NotNil(t, client)
		test.EqOp(t, 5*time.Second, client.Timeout)
	})

	T.Run("with transport", func(t *testing.T) {
		t.Parallel()

		client := newClient(t, WithTransport(stubRoundTripper{}))
		must.NotNil(t, client)

		_, ok := client.Transport.(stubRoundTripper)
		test.True(t, ok)
	})

	T.Run("with transport still wraps in tracing", func(t *testing.T) {
		t.Parallel()

		client := newClient(t, WithTransport(stubRoundTripper{}), WithTracing(true))
		must.NotNil(t, client)

		_, ok := client.Transport.(stubRoundTripper)
		test.False(t, ok)
	})
}

// followedRedirect asserts the client went where the origin pointed it and came
// back with the target's answer, which is what every client did before
// WithFollowRedirects existed.
func followedRedirect(t *testing.T, client *http.Client) {
	t.Helper()

	pair := newRedirectPair(t)

	resp, err := get(t.Context(), client, pair.origin)
	must.NoError(t, err)
	t.Cleanup(func() { _ = resp.Body.Close() })

	test.EqOp(t, http.StatusOK, resp.StatusCode)
	test.EqOp(t, int32(1), pair.originHits.Load())
	test.EqOp(t, int32(1), pair.targetHits.Load())
}

// refusedRedirect asserts the 3xx itself came back as the response, and that
// the host it named heard nothing at all.
func refusedRedirect(t *testing.T, client *http.Client) {
	t.Helper()

	pair := newRedirectPair(t)

	resp, err := get(t.Context(), client, pair.origin)
	must.NoError(t, err)
	t.Cleanup(func() { _ = resp.Body.Close() })

	test.EqOp(t, http.StatusFound, resp.StatusCode)
	test.EqOp(t, pair.location, resp.Header.Get("Location"))
	test.EqOp(t, int32(1), pair.originHits.Load())
	test.EqOp(t, int32(0), pair.targetHits.Load())
}

func TestNewHTTPClientRedirects(T *testing.T) {
	T.Parallel()

	T.Run("followed by default", func(t *testing.T) {
		t.Parallel()

		followedRedirect(t, newClient(t))
	})

	T.Run("followed when asked", func(t *testing.T) {
		t.Parallel()

		followedRedirect(t, newClient(t, WithFollowRedirects(true)))
	})

	T.Run("refused, the 3xx is the response", func(t *testing.T) {
		t.Parallel()

		refusedRedirect(t, newClient(t, WithFollowRedirects(false)))
	})

	// The case the option exists for: a followed redirect passes back through
	// the signing transport, so the host it names would receive a validly
	// signed request.
	T.Run("refused, a signing client sends the target nothing", func(t *testing.T) {
		t.Parallel()

		refusedRedirect(t, newClient(t,
			WithRequestSigning(testSigner(t, &steppingClock{now: signedAt})),
			WithFollowRedirects(false),
		))
	})

	T.Run("refused by default when the client signs", func(t *testing.T) {
		t.Parallel()

		refusedRedirect(t, newClient(t, WithRequestSigning(testSigner(t, &steppingClock{now: signedAt}))))
	})

	T.Run("refused by default when the client authorizes", func(t *testing.T) {
		t.Parallel()

		refusedRedirect(t, newClient(t, WithAuthorization(bearerForTenant)))
	})

	// The config is an option list like any other, and one that never mentioned
	// redirects must not read as having asked for them.
	T.Run("refused by default when a signing client is built from a config", func(t *testing.T) {
		t.Parallel()

		refusedRedirect(t, newClient(t, append((&Config{}).Options(),
			WithRequestSigning(testSigner(t, &steppingClock{now: signedAt})),
		)...))
	})

	// The option order must not matter: the default is resolved once they have
	// all been applied.
	T.Run("followed by a signing client that asks, in either order", func(t *testing.T) {
		t.Parallel()

		signing := WithRequestSigning(testSigner(t, &steppingClock{now: signedAt}))

		followedRedirect(t, newClient(t, signing, WithFollowRedirects(true)))
		followedRedirect(t, newClient(t, WithFollowRedirects(true), signing))
	})

	// A 307 repeats the method and the body, which is what hands another host a
	// signed request it can use.
	T.Run("a signed body is not repeated to a 307's target unless asked", func(t *testing.T) {
		t.Parallel()

		var signedHits atomic.Int32

		target := httptest.NewServer(http.HandlerFunc(func(_ http.ResponseWriter, req *http.Request) {
			body, err := io.ReadAll(req.Body)
			test.NoError(t, err)

			if string(body) == "payload" {
				signedHits.Add(1)
			}
		}))
		t.Cleanup(target.Close)

		origin := httptest.NewServer(http.RedirectHandler(target.URL, http.StatusTemporaryRedirect))
		t.Cleanup(origin.Close)

		signing := WithRequestSigning(testSigner(t, &steppingClock{now: signedAt}))

		resp, err := post(t.Context(), newClient(t, signing), origin.URL, strings.NewReader("payload"))
		must.NoError(t, err)
		must.NoError(t, resp.Body.Close())
		test.EqOp(t, http.StatusTemporaryRedirect, resp.StatusCode)
		test.EqOp(t, int32(0), signedHits.Load())

		resp, err = post(t.Context(), newClient(t, signing, WithFollowRedirects(true)), origin.URL, strings.NewReader("payload"))
		must.NoError(t, err)
		must.NoError(t, resp.Body.Close())
		test.EqOp(t, http.StatusOK, resp.StatusCode)
		test.EqOp(t, int32(1), signedHits.Load())
	})

	// The policy lives on the client rather than in a transport, so a caller's
	// own transport does not take it out of play.
	T.Run("refused over a caller's transport", func(t *testing.T) {
		t.Parallel()

		refusedRedirect(t, newClient(t, WithTransport(http.DefaultTransport), WithFollowRedirects(false)))
	})

	T.Run("a later option turns following back on", func(t *testing.T) {
		t.Parallel()

		followedRedirect(t, newClient(t, WithFollowRedirects(false), WithFollowRedirects(true)))
	})
}

func TestNewHTTPClientHTTP2(T *testing.T) {
	T.Parallel()

	T.Run("negotiated with a server that speaks it", func(t *testing.T) {
		t.Parallel()

		server := httptest.NewUnstartedServer(http.HandlerFunc(func(res http.ResponseWriter, req *http.Request) {
			_, err := io.WriteString(res, req.Proto)
			test.NoError(t, err)
		}))
		server.EnableHTTP2 = true
		server.StartTLS()
		t.Cleanup(server.Close)

		client := newClient(t)

		transport, ok := client.Transport.(*http.Transport)
		must.True(t, ok)

		trusted, ok := server.Client().Transport.(*http.Transport)
		must.True(t, ok)

		transport.TLSClientConfig = &tls.Config{RootCAs: trusted.TLSClientConfig.RootCAs, MinVersion: tls.VersionTLS12}

		resp, err := get(t.Context(), client, server.URL)
		must.NoError(t, err)
		test.EqOp(t, 2, resp.ProtoMajor)
		test.EqOp(t, "HTTP/2.0", readBody(t, resp))
	})
}
