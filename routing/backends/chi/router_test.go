package chi

import (
	"net/http"
	"net/http/httptest"
	"testing"

	"github.com/primandproper/primitives-go/v3/observability"
	metricsnoop "github.com/primandproper/primitives-go/v3/observability/metrics/noop"
	"github.com/primandproper/primitives-go/v3/routing"

	"github.com/go-chi/chi/v5"
	"github.com/go-chi/chi/v5/middleware"
	"github.com/shoenig/test"
	"github.com/shoenig/test/must"
)

func newTestBackend(t *testing.T, cfg *Config) routing.Backend {
	t.Helper()

	return NewBackend(cfg)
}

func TestNewBackend(T *testing.T) {
	T.Parallel()

	T.Run("returns a usable backend", func(t *testing.T) {
		t.Parallel()

		b := newTestBackend(t, &Config{ServiceName: t.Name()})
		test.NotNil(t, b)
		test.NotNil(t, b.Handler())
	})
}

func TestBackend_HandleAndPathValue(T *testing.T) {
	T.Parallel()

	T.Run("registers a route and resolves path values", func(t *testing.T) {
		t.Parallel()

		b := newTestBackend(t, &Config{ServiceName: t.Name()})

		var gotID string
		b.Handle(http.MethodGet, "/things/{id}", http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
			gotID = b.PathValue(r, "id")
			w.WriteHeader(http.StatusNoContent)
		}))

		rec := httptest.NewRecorder()
		b.Handler().ServeHTTP(rec, httptest.NewRequestWithContext(t.Context(), http.MethodGet, "/things/42", http.NoBody))

		test.EqOp(t, http.StatusNoContent, rec.Code)
		test.EqOp(t, "42", gotID)
	})
}

func TestBackend_Use(T *testing.T) {
	T.Parallel()

	T.Run("applies middleware and drops nils", func(t *testing.T) {
		t.Parallel()

		b := newTestBackend(t, &Config{ServiceName: t.Name()})

		// nil is filtered by httpmw.Convert; the real middleware sets a header.
		b.Use(nil, func(next http.Handler) http.Handler {
			return http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
				w.Header().Set("X-Middleware", "on")
				next.ServeHTTP(w, r)
			})
		})

		b.Handle(http.MethodGet, "/u", http.HandlerFunc(func(w http.ResponseWriter, _ *http.Request) {
			w.WriteHeader(http.StatusOK)
		}))

		rec := httptest.NewRecorder()
		b.Handler().ServeHTTP(rec, httptest.NewRequestWithContext(t.Context(), http.MethodGet, "/u", http.NoBody))

		test.EqOp(t, http.StatusOK, rec.Code)
		test.EqOp(t, "on", rec.Header().Get("X-Middleware"))
	})
}

func Test_buildChiMux_CORS(T *testing.T) {
	T.Parallel()

	mux := buildChiMux(
		observability.NewObserverForTest(T.Name()),
		metricsnoop.NewMetricsProvider(),
		&Config{ValidDomains: []string{"example.com"}, EnableCORSForLocalhost: true},
		newOptions(nil),
	)
	mux.Get("/", func(w http.ResponseWriter, _ *http.Request) { w.WriteHeader(http.StatusOK) })

	allowOrigin := func(t *testing.T, origin string) string {
		t.Helper()

		req, err := http.NewRequestWithContext(t.Context(), http.MethodGet, "/", http.NoBody)
		must.NoError(t, err)
		req.Header.Set("Origin", origin)

		rec := httptest.NewRecorder()
		mux.ServeHTTP(rec, req)

		return rec.Header().Get("Access-Control-Allow-Origin")
	}

	cases := []struct {
		name   string
		origin string
		want   string
	}{
		{name: "https on allowed host is echoed", origin: "https://example.com", want: "https://example.com"},
		{name: "http on allowed host is rejected", origin: "http://example.com", want: ""},
		{name: "http localhost is allowed", origin: "http://localhost", want: "http://localhost"},
		{name: "disallowed host is rejected", origin: "https://evil.example", want: ""},
		{name: "unparseable origin is rejected", origin: "http://\x7f", want: ""},
	}

	for _, tc := range cases {
		T.Run(tc.name, func(t *testing.T) {
			t.Parallel()

			test.EqOp(t, tc.want, allowOrigin(t, tc.origin))
		})
	}
}

// chi's own middleware, and a chi router this one is mounted on, name the path to
// route by in the route context rather than in the URL.
func TestBackend_RoutePathFromChi(T *testing.T) {
	T.Parallel()

	stripped := newTestBackend(T, &Config{ServiceName: T.Name()})
	stripped.Use(middleware.StripSlashes)

	inner := newTestBackend(T, &Config{ServiceName: T.Name()})
	outer := chi.NewRouter()
	outer.Mount("/v1", inner.Handler())

	for _, b := range []routing.Backend{stripped, inner} {
		b.Handle(http.MethodGet, "/café/{id}", http.HandlerFunc(func(res http.ResponseWriter, req *http.Request) {
			res.Header().Set("X-Id", b.PathValue(req, "id"))
		}))
	}

	for _, tc := range []struct {
		handler http.Handler
		name    string
		prefix  string
		suffix  string
	}{
		{name: "StripSlashes", handler: stripped.Handler(), suffix: "/"},
		{name: "mounted", handler: outer, prefix: "/v1"},
	} {
		for escaped, id := range map[string]string{"x": "x", "a%2Fb": "a/b", "a%252Fb": "a%2Fb"} {
			// StripSlashes reads the decoded path, so an escaped slash is already a
			// separator by the time this backend sees it.
			if tc.name == "StripSlashes" && id == "a/b" {
				continue
			}

			for method, status := range map[string]int{
				http.MethodGet:  http.StatusOK,
				http.MethodHead: http.StatusOK,
				http.MethodPost: http.StatusMethodNotAllowed,
			} {
				T.Run(tc.name+" "+method+" "+escaped, func(t *testing.T) {
					t.Parallel()

					rec := httptest.NewRecorder()
					target := tc.prefix + "/caf%C3%A9/" + escaped + tc.suffix
					tc.handler.ServeHTTP(rec, httptest.NewRequestWithContext(t.Context(), method, target, http.NoBody))

					test.EqOp(t, status, rec.Code)

					if status == http.StatusOK {
						test.EqOp(t, id, rec.Header().Get("X-Id"))
					}
				})
			}
		}
	}
}
