package stdlib

import (
	"net/http"
	"net/http/httptest"
	"testing"

	"github.com/primandproper/primitives-go/v3/routing"

	"github.com/shoenig/test"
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

	T.Run("method scoping rejects the wrong verb", func(t *testing.T) {
		t.Parallel()

		b := newTestBackend(t, &Config{ServiceName: t.Name()})

		b.Handle(http.MethodGet, "/only-get", http.HandlerFunc(func(w http.ResponseWriter, _ *http.Request) {
			w.WriteHeader(http.StatusOK)
		}))

		rec := httptest.NewRecorder()
		b.Handler().ServeHTTP(rec, httptest.NewRequestWithContext(t.Context(), http.MethodPost, "/only-get", http.NoBody))

		test.EqOp(t, http.StatusMethodNotAllowed, rec.Code)
	})
}

func TestBackend_Use(T *testing.T) {
	T.Parallel()

	T.Run("applies middleware and drops nils", func(t *testing.T) {
		t.Parallel()

		b := newTestBackend(t, &Config{ServiceName: t.Name()})

		// nil is filtered by Convert; the real middleware sets a header.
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

	T.Run("middleware registered after Handler is not lost mid-setup", func(t *testing.T) {
		t.Parallel()

		b := newTestBackend(t, &Config{ServiceName: t.Name()})
		b.Handle(http.MethodGet, "/late", http.HandlerFunc(func(w http.ResponseWriter, _ *http.Request) {
			w.WriteHeader(http.StatusOK)
		}))

		// Handler is memoized on first call; routes wrapped by reference still serve.
		first := b.Handler()
		second := b.Handler()
		test.NotNil(t, first)
		test.NotNil(t, second)

		rec := httptest.NewRecorder()
		second.ServeHTTP(rec, httptest.NewRequestWithContext(t.Context(), http.MethodGet, "/late", http.NoBody))
		test.EqOp(t, http.StatusOK, rec.Code)
	})
}

func TestBackend_Recovery(T *testing.T) {
	T.Parallel()

	T.Run("panicking handler yields a 500, not a severed connection", func(t *testing.T) {
		t.Parallel()

		b := newTestBackend(t, &Config{ServiceName: t.Name()})
		b.Handle(http.MethodGet, "/boom", http.HandlerFunc(func(http.ResponseWriter, *http.Request) {
			panic("kaboom")
		}))

		rec := httptest.NewRecorder()
		b.Handler().ServeHTTP(rec, httptest.NewRequestWithContext(t.Context(), http.MethodGet, "/boom", http.NoBody))

		test.EqOp(t, http.StatusInternalServerError, rec.Code)
	})
}

func TestBackend_CORS(T *testing.T) {
	T.Parallel()

	b := newTestBackend(T, &Config{ServiceName: T.Name(), ValidDomains: []string{"example.com"}, EnableCORSForLocalhost: true})
	b.Handle(http.MethodGet, "/", http.HandlerFunc(func(w http.ResponseWriter, _ *http.Request) { w.WriteHeader(http.StatusOK) }))
	handler := b.Handler()

	allowOrigin := func(t *testing.T, origin string) string {
		t.Helper()

		req := httptest.NewRequestWithContext(t.Context(), http.MethodGet, "/", http.NoBody)
		req.Header.Set("Origin", origin)

		rec := httptest.NewRecorder()
		handler.ServeHTTP(rec, req)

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
	}

	for _, tc := range cases {
		T.Run(tc.name, func(t *testing.T) {
			t.Parallel()

			test.EqOp(t, tc.want, allowOrigin(t, tc.origin))
		})
	}
}

// ServeMux offers a redirect to "/docs/" ahead of the catch-all that matches
// "/docs", so a route beneath a path used to hide the fallback for the path.
func TestBackend_CatchAllBesideASubtree(T *testing.T) {
	T.Parallel()

	b := newTestBackend(T, &Config{ServiceName: T.Name()})

	for _, pattern := range []string{
		"/{path...}",
		"/docs/{path...}",
		"/slashed/",
		"/orgs/{org}/{path...}",
		"/orgs/{org}/teams/{path...}",
		"/exact/{path...}",
		"/exact",
	} {
		b.Handle(http.MethodGet, pattern, http.HandlerFunc(func(res http.ResponseWriter, req *http.Request) {
			res.Header().Set("X-Route", pattern)
			res.Header().Set("X-Pattern", req.Pattern)
			res.Header().Set("X-Org", b.PathValue(req, "org"))
			res.Header().Set("X-Rest", b.PathValue(req, "path"))
			res.Header().Set("X-Url", req.URL.String())
		}))
	}

	b.Handle(http.MethodPost, "/posted/{path...}", http.HandlerFunc(func(http.ResponseWriter, *http.Request) {}))

	for _, tc := range []struct{ target, route, org, rest string }{
		{target: "/", route: "/{path...}"},
		{target: "/other", route: "/{path...}", rest: "other"},
		{target: "/docs", route: "/{path...}", rest: "docs"},
		{target: "/docs?q=1", route: "/{path...}", rest: "docs"},
		{target: "/docs/", route: "/docs/{path...}"},
		{target: "/docs/a/b", route: "/docs/{path...}", rest: "a/b"},
		{target: "/slashed", route: "/{path...}", rest: "slashed"},
		{target: "/slashed/more", route: "/{path...}", rest: "slashed/more"},
		{target: "/exact", route: "/exact"},
		{target: "/orgs/x", route: "/{path...}", rest: "orgs/x"},
		{target: "/orgs/x%2Fy/teams", route: "/orgs/{org}/{path...}", org: "x/y", rest: "teams"},
		{target: "/orgs/x/teams/a%2Fb", route: "/orgs/{org}/teams/{path...}", org: "x", rest: "a/b"},
	} {
		for _, method := range []string{http.MethodGet, http.MethodHead} {
			T.Run(method+" "+tc.target, func(t *testing.T) {
				t.Parallel()

				rec := httptest.NewRecorder()
				b.Handler().ServeHTTP(rec, httptest.NewRequestWithContext(t.Context(), method, tc.target, http.NoBody))

				test.EqOp(t, http.StatusOK, rec.Code)
				test.EqOp(t, tc.route, rec.Header().Get("X-Route"))
				test.EqOp(t, "GET "+tc.route, rec.Header().Get("X-Pattern"))
				test.EqOp(t, tc.org, rec.Header().Get("X-Org"))
				test.EqOp(t, tc.rest, rec.Header().Get("X-Rest"))
				test.EqOp(t, tc.target, rec.Header().Get("X-Url"))
			})
		}
	}

	for target, allow := range map[string]string{"/docs": "GET, HEAD", "/posted": "GET, HEAD", "/posted/x": "GET, HEAD, POST"} {
		T.Run("DELETE "+target, func(t *testing.T) {
			t.Parallel()

			rec := httptest.NewRecorder()
			b.Handler().ServeHTTP(rec, httptest.NewRequestWithContext(t.Context(), http.MethodDelete, target, http.NoBody))

			test.EqOp(t, http.StatusMethodNotAllowed, rec.Code)
			test.EqOp(t, allow, rec.Header().Get("Allow"))
		})
	}
}
