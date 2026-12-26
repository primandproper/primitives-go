package httpmw

import (
	"net/http"
	"net/http/httptest"
	"net/url"
	"testing"

	"github.com/shoenig/test"
)

func TestExactPath(T *testing.T) {
	T.Parallel()

	for target, expected := range map[string]int{
		"/":            http.StatusNoContent,
		"/a":           http.StatusNoContent,
		"/a/":          http.StatusNoContent,
		"/a/b.c":       http.StatusNoContent,
		"/a/...":       http.StatusNoContent,
		"/a/x%2F%2Fy":  http.StatusNoContent,
		"/a/%2E%2E":    http.StatusNoContent,
		"/a//b":        http.StatusNotFound,
		"/a//":         http.StatusNotFound,
		"//":           http.StatusNotFound,
		"//evil.test/": http.StatusNotFound,
		"/a/./b":       http.StatusNotFound,
		"/a/..":        http.StatusNotFound,
		"/a/../b":      http.StatusNotFound,
		"/a/../":       http.StatusNotFound,
	} {
		T.Run(target, func(t *testing.T) {
			t.Parallel()

			h := ExactPath(http.HandlerFunc(func(res http.ResponseWriter, _ *http.Request) {
				res.WriteHeader(http.StatusNoContent)
			}))

			test.EqOp(t, expected, serve(t, h, http.MethodGet, target).Code)
		})
	}

	T.Run("an empty path is the root", func(t *testing.T) {
		t.Parallel()

		var got string

		h := ExactPath(http.HandlerFunc(func(_ http.ResponseWriter, req *http.Request) { got = req.URL.Path }))

		req := httptest.NewRequestWithContext(t.Context(), http.MethodGet, "/", http.NoBody)
		req.URL = &url.URL{}
		h.ServeHTTP(httptest.NewRecorder(), req)

		test.EqOp(t, "/", got)
		test.EqOp(t, "", req.URL.Path)
	})
}
