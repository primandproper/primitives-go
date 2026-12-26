package oauth2server_test

import (
	"encoding/json"
	"fmt"
	"net/http"
	"net/http/httptest"
	"strings"
	"testing"

	"github.com/primandproper/primitives-go/v3/authentication/oauth2server"
	"github.com/primandproper/primitives-go/v3/authentication/oauth2server/memory"
	"github.com/primandproper/primitives-go/v3/encoding"
	platformerrors "github.com/primandproper/primitives-go/v3/errors"
	"github.com/primandproper/primitives-go/v3/observability/metrics"
	metricsmock "github.com/primandproper/primitives-go/v3/observability/metrics/mock"
	metricsnoop "github.com/primandproper/primitives-go/v3/observability/metrics/noop"
	"github.com/primandproper/primitives-go/v3/routing"
	"github.com/primandproper/primitives-go/v3/routing/backends/chi"

	"github.com/shoenig/test"
	"github.com/shoenig/test/must"
	"go.opentelemetry.io/otel/metric"
)

// newTestRouter builds a router for the mount cases.
func newTestRouter(t *testing.T) *routing.Router {
	t.Helper()

	return routing.New(
		chi.NewBackend(&chi.Config{ServiceName: "oauth2server-test"}),
		encoding.NewServerEncoderDecoder(encoding.ContentTypeJSON),
	)
}

func TestServer_Mount(T *testing.T) {
	T.Parallel()

	T.Run("registers every endpoint at the path its RFC fixes", func(t *testing.T) {
		t.Parallel()

		router := newTestRouter(t)

		server, err := oauth2server.NewServer(testIssuer, memory.NewStore(), &passwordAuthenticator{})
		must.NoError(t, err)

		server.Mount(router)
		must.NoError(t, router.Err())

		mounted := httptest.NewServer(router.Handler())
		t.Cleanup(mounted.Close)

		// Both /authorize methods, because the GET renders the form and the POST
		// signs in — a Mount that registered only one would leave a login form
		// that posts to a 405.
		for _, tc := range []struct {
			method string
			path   string
			status int
		}{
			{http.MethodGet, oauth2server.PathAuthorizationServerMetadata, http.StatusOK},
			{http.MethodGet, oauth2server.PathAuthorize, http.StatusBadRequest},
			{http.MethodPost, oauth2server.PathAuthorize, http.StatusBadRequest},
			{http.MethodPost, oauth2server.PathToken, http.StatusUnauthorized},
			{http.MethodPost, oauth2server.PathRegister, http.StatusBadRequest},
			{http.MethodPost, oauth2server.PathRevoke, http.StatusUnauthorized},
		} {
			req, reqErr := http.NewRequestWithContext(t.Context(), tc.method, mounted.URL+tc.path, http.NoBody)
			must.NoError(t, reqErr)

			res, doErr := mounted.Client().Do(req)
			must.NoError(t, doErr)
			must.NoError(t, res.Body.Close())

			// The status is the endpoint's own answer to an empty request rather
			// than a 404 or a 405, which is what says the route is this handler.
			test.EqOp(t, tc.status, res.StatusCode)
		}
	})

	T.Run("leaves the registration route unmounted when registration is not served", func(t *testing.T) {
		t.Parallel()

		router := newTestRouter(t)

		server, err := oauth2server.NewServer(testIssuer, memory.NewStore(), &passwordAuthenticator{},
			oauth2server.WithDynamicRegistration(false))
		must.NoError(t, err)

		server.Mount(router)
		must.NoError(t, router.Err())

		mounted := httptest.NewServer(router.Handler())
		t.Cleanup(mounted.Close)

		for _, tc := range []struct {
			path   string
			status int
		}{
			// Not routed at all, which is what the discovery document now says
			// by leaving registration_endpoint out.
			{oauth2server.PathRegister, http.StatusNotFound},

			// The other five untouched: this switch turns off one endpoint, not
			// the server.
			{oauth2server.PathRevoke, http.StatusUnauthorized},
		} {
			req, reqErr := http.NewRequestWithContext(t.Context(), http.MethodPost, mounted.URL+tc.path, http.NoBody)
			must.NoError(t, reqErr)

			res, doErr := mounted.Client().Do(req)
			must.NoError(t, doErr)
			must.NoError(t, res.Body.Close())

			test.EqOp(t, tc.status, res.StatusCode)
		}
	})

	T.Run("runs the middleware it was given", func(t *testing.T) {
		t.Parallel()

		router := newTestRouter(t)

		server, err := oauth2server.NewServer(testIssuer, memory.NewStore(), &passwordAuthenticator{})
		must.NoError(t, err)

		// The slot a deployment puts a rate limiter in front of /register in,
		// which is the one endpoint here an anonymous caller writes rows
		// through.
		server.Mount(router, func(next http.Handler) http.Handler {
			return http.HandlerFunc(func(res http.ResponseWriter, req *http.Request) {
				res.Header().Set("X-Limited", "yes")
				next.ServeHTTP(res, req)
			})
		})
		must.NoError(t, router.Err())

		mounted := httptest.NewServer(router.Handler())
		t.Cleanup(mounted.Close)

		req, err := http.NewRequestWithContext(t.Context(), http.MethodGet,
			mounted.URL+oauth2server.PathAuthorizationServerMetadata, http.NoBody)
		must.NoError(t, err)

		res, err := mounted.Client().Do(req)
		must.NoError(t, err)
		must.NoError(t, res.Body.Close())

		test.EqOp(t, "yes", res.Header.Get("X-Limited"))
	})
}

func TestResourceMetadata_Mount(T *testing.T) {
	T.Parallel()

	T.Run("registers the document at the well-known path", func(t *testing.T) {
		t.Parallel()

		router := newTestRouter(t)

		doc, err := oauth2server.NewResourceMetadata(testResource, []string{testIssuer})
		must.NoError(t, err)

		doc.Mount(router)
		must.NoError(t, router.Err())

		mounted := httptest.NewServer(router.Handler())
		t.Cleanup(mounted.Close)

		req, err := http.NewRequestWithContext(t.Context(), http.MethodGet,
			mounted.URL+oauth2server.PathProtectedResourceMetadata, http.NoBody)
		must.NoError(t, err)

		res, err := mounted.Client().Do(req)
		must.NoError(t, err)
		t.Cleanup(func() { _ = res.Body.Close() })

		test.EqOp(t, http.StatusOK, res.StatusCode)
		test.StrContains(t, readBody(t, res), testResource)
	})
}

// A resource with a path, on a router where only Mount was called: whatever a
// client goes by, it has to reach the document.
func TestResourceMetadata_Mount_resourceWithPath(T *testing.T) {
	T.Parallel()

	const resource = "https://api.example/mcp"

	doc, err := oauth2server.NewResourceMetadata(resource, []string{testIssuer})
	must.NoError(T, err)

	server, err := oauth2server.NewServer(testIssuer, memory.NewStore(), &passwordAuthenticator{})
	must.NoError(T, err)

	verifier, err := oauth2server.NewVerifier(doc, server)
	must.NoError(T, err)

	router := newTestRouter(T)
	router.Handle(http.MethodPost, "/mcp", http.NotFoundHandler(), verifier.Middleware())
	doc.Mount(router)
	must.NoError(T, router.Err())

	handler := router.Handler()

	refused := httptest.NewRecorder()
	handler.ServeHTTP(refused, httptest.NewRequestWithContext(T.Context(), http.MethodPost, resource, http.NoBody))
	must.EqOp(T, http.StatusUnauthorized, refused.Code)

	challenge := refused.Header().Get("WWW-Authenticate")
	_, advertised, found := strings.Cut(challenge, `resource_metadata="`)
	must.True(T, found)
	advertised, _, _ = strings.Cut(advertised, `"`)

	for name, target := range map[string]string{
		"the address the challenge names":  advertised,
		"the address RFC 9728 derives":     "https://api.example/.well-known/oauth-protected-resource/mcp",
		"the address previously published": "https://api.example/mcp/.well-known/oauth-protected-resource",
	} {
		T.Run(name, func(t *testing.T) {
			t.Parallel()

			recorder := httptest.NewRecorder()
			handler.ServeHTTP(recorder, httptest.NewRequestWithContext(t.Context(), http.MethodGet, target, http.NoBody))

			must.EqOp(t, http.StatusOK, recorder.Code)
			test.StrContains(t, recorder.Body.String(), `"resource":"`+resource+`"`)
		})
	}
}

// An issuer with a path, read the way a client reads it: the document from where
// RFC 8414 puts it, then every endpoint from the document.
func TestServer_issuerWithPath(T *testing.T) {
	T.Parallel()

	for _, issuer := range []string{"https://auth.example/tenant1", "https://auth.example/tenant1/"} {
		server, err := oauth2server.NewServer(issuer, memory.NewStore(), &passwordAuthenticator{})
		must.NoError(T, err)
		test.EqOp(T, "/.well-known/oauth-authorization-server/tenant1", server.MetadataPath())

		router := newTestRouter(T)
		server.Mount(router)
		must.NoError(T, router.Err())

		for name, handler := range map[string]http.Handler{"Mount": router.Handler(), "Handler": server.Handler()} {
			T.Run(name+" "+issuer, func(t *testing.T) {
				t.Parallel()

				send := func(method, target string) *httptest.ResponseRecorder {
					recorder := httptest.NewRecorder()
					handler.ServeHTTP(recorder, httptest.NewRequestWithContext(t.Context(), method, target, http.NoBody))

					return recorder
				}

				served := send(http.MethodGet, "https://auth.example/.well-known/oauth-authorization-server/tenant1")
				must.EqOp(t, http.StatusOK, served.Code)

				var doc oauth2server.AuthorizationServerMetadata
				must.NoError(t, json.Unmarshal(served.Body.Bytes(), &doc))
				test.EqOp(t, "https://auth.example/tenant1", doc.Issuer)
				test.EqOp(t, "https://auth.example/tenant1/authorize", doc.AuthorizationEndpoint)

				// Each endpoint's own answer to an empty request, not a 404 or 405.
				test.EqOp(t, http.StatusBadRequest, send(http.MethodGet, doc.AuthorizationEndpoint).Code)
				test.EqOp(t, http.StatusBadRequest, send(http.MethodPost, doc.AuthorizationEndpoint).Code)
				test.EqOp(t, http.StatusUnauthorized, send(http.MethodPost, doc.TokenEndpoint).Code)
				test.EqOp(t, http.StatusBadRequest, send(http.MethodPost, doc.RegistrationEndpoint).Code)
				test.EqOp(t, http.StatusUnauthorized, send(http.MethodPost, doc.RevocationEndpoint).Code)
			})
		}
	}
}

// failingMetricsProvider serves the noop provider's instruments for every name
// except failOn, which reports an error. It walks NewServer's instrument setup
// one failure at a time.
func failingMetricsProvider(failOn string) metrics.Provider {
	base := metricsnoop.NewMetricsProvider()
	boom := platformerrors.New("instrument unavailable")

	return &metricsmock.ProviderMock{
		NewInt64CounterFunc: func(name string, opts ...metric.Int64CounterOption) (metrics.Int64Counter, error) {
			if name == failOn {
				return nil, boom
			}

			return base.NewInt64Counter(name, opts...)
		},
		NewFloat64HistogramFunc: func(name string, opts ...metric.Float64HistogramOption) (metrics.Float64Histogram, error) {
			if name == failOn {
				return nil, boom
			}

			return base.NewFloat64Histogram(name, opts...)
		},
	}
}

func TestNewServer_instrumentFailures(T *testing.T) {
	T.Parallel()

	// Every instrument NewServer creates, with the message it wraps the failure
	// in. An instrument added without a matching error path shows up here as a
	// construction that unexpectedly succeeds.
	for _, tc := range []struct {
		instrument string
		wantErr    string
	}{
		{"requests", "creating oauth2server request counter"},
		{"errors", "creating oauth2server error counter"},
		{"latency_ms", "creating oauth2server latency histogram"},
		{"codes_issued", "creating authorization codes issued counter"},
		{"tokens_issued", "creating tokens issued counter"},
		{"clients_registered", "creating clients registered counter"},
		{"refresh_reuse_detected", "creating refresh reuse counter"},
		{"revocations", "creating revocations counter"},
	} {
		T.Run(tc.instrument, func(t *testing.T) {
			t.Parallel()

			server, err := oauth2server.NewServer(testIssuer, memory.NewStore(), &passwordAuthenticator{},
				oauth2server.WithMetricsProvider(failingMetricsProvider(fmt.Sprintf("oauth2server_%s", tc.instrument))))

			test.Nil(t, server)
			must.Error(t, err)
			test.StrContains(t, err.Error(), tc.wantErr)
		})
	}
}
