package conformance

import (
	"fmt"
	"net/http"
	"net/http/httptest"
	"slices"
	"strings"
	"testing"

	"github.com/primandproper/primitives-go/v3/routing"

	"github.com/shoenig/test"
	"pgregory.net/rapid"
)

// drawPath draws a path of up to three segments, with or without a trailing
// slash. The segments share prefixes, which is what splits a radix tree's nodes.
// With params set, a segment may be a parameter, named after its position because
// some of the libraries refuse two names for one.
func drawPath(t *rapid.T, label string, params bool) string {
	var path strings.Builder

	for i := range rapid.IntRange(0, 3).Draw(t, label+" segments") {
		segments := []string{"a", "ab", "abc", "b"}
		if params {
			segments = append(segments, fmt.Sprintf("{p%d}", i))
		} else {
			segments = append(segments, "a%2Fb")
		}

		path.WriteString("/" + rapid.SampledFrom(segments).Draw(t, label))
	}

	if path.Len() == 0 || rapid.Bool().Draw(t, label+" slash") {
		path.WriteString("/")
	}

	return path.String()
}

// TestProperty_Backends_AgreeOnTheAnswer compares every backend with the stdlib
// one. Route sets that ServeMux refuses as ambiguous are not compared, since
// nothing says which route should win, and a set another library refuses is not
// compared for that library.
func TestProperty_Backends_AgreeOnTheAnswer(t *testing.T) {
	t.Parallel()

	rapid.Check(t, func(t *rapid.T) {
		type route struct{ method, pattern string }

		var routes []route

		for range rapid.IntRange(1, 6).Draw(t, "routes") {
			r := route{
				method:  rapid.SampledFrom([]string{http.MethodGet, http.MethodGet, http.MethodPost}).Draw(t, "method"),
				pattern: drawPath(t, "pattern", true),
			}
			if !slices.Contains(routes, r) {
				routes = append(routes, r)
			}
		}

		// build returns nil when the library refuses the routes.
		build := func(impl implementation) (b routing.Backend) {
			defer func() {
				if recover() != nil {
					b = nil
				}
			}()

			b = impl.newBackend("property")
			for _, r := range routes {
				b.Handle(r.method, r.pattern, http.HandlerFunc(func(res http.ResponseWriter, req *http.Request) {
					fmt.Fprintf(res, "%s %s %q %q %q", r.method, r.pattern,
						b.PathValue(req, "p0"), b.PathValue(req, "p1"), b.PathValue(req, "p2"))
				}))
			}

			return b
		}

		backends := map[string]routing.Backend{}
		for _, impl := range implementations {
			if b := build(impl); b != nil {
				backends[impl.name] = b
			}
		}

		if backends["stdlib"] == nil {
			return
		}

		for range 10 {
			method := rapid.SampledFrom([]string{http.MethodGet, http.MethodHead, http.MethodPost, http.MethodDelete}).Draw(t, "request method")
			target := drawPath(t, "target", false)

			answer := func(b routing.Backend) string {
				rec := httptest.NewRecorder()
				b.Handler().ServeHTTP(rec, httptest.NewRequestWithContext(t.Context(), method, target, http.NoBody))

				return fmt.Sprintf("%d %q %s", rec.Code, rec.Header().Get("Allow"), rec.Body)
			}

			expected := answer(backends["stdlib"])
			for name, b := range backends {
				test.EqOp(t, expected, answer(b), test.Sprintf("%s: %s %s with %v", name, method, target, routes))
			}
		}
	})
}
