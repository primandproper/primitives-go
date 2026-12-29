package http

import (
	"net/http"
	"net/http/httptest"
	"os"
	"path/filepath"
	"testing"

	"github.com/shoenig/test"
	"github.com/shoenig/test/must"
)

func TestRootLevelAssetsHandler(T *testing.T) {
	T.Parallel()

	T.Run("serves root-level file", func(t *testing.T) {
		t.Parallel()

		dir := t.TempDir()
		err := os.WriteFile(filepath.Join(dir, "robots.txt"), []byte("User-agent: *"), 0o600)
		must.NoError(t, err)

		handler := RootLevelAssetsHandler(dir)
		req := httptest.NewRequestWithContext(t.Context(), http.MethodGet, "/robots.txt", http.NoBody)
		w := httptest.NewRecorder()

		handler.ServeHTTP(w, req)

		test.EqOp(t, http.StatusOK, w.Code)
		test.StrContains(t, w.Body.String(), "User-agent")
	})

	T.Run("returns 404 for subdirectory paths", func(t *testing.T) {
		t.Parallel()

		dir := t.TempDir()
		handler := RootLevelAssetsHandler(dir)
		req := httptest.NewRequestWithContext(t.Context(), http.MethodGet, "/sub/file.txt", http.NoBody)
		w := httptest.NewRecorder()

		handler.ServeHTTP(w, req)

		test.EqOp(t, http.StatusNotFound, w.Code)
	})

	T.Run("returns 404 for nonexistent file", func(t *testing.T) {
		t.Parallel()

		dir := t.TempDir()
		handler := RootLevelAssetsHandler(dir)
		req := httptest.NewRequestWithContext(t.Context(), http.MethodGet, "/nonexistent.txt", http.NoBody)
		w := httptest.NewRecorder()

		handler.ServeHTTP(w, req)

		test.EqOp(t, http.StatusNotFound, w.Code)
	})

	T.Run("returns 404 for directory", func(t *testing.T) {
		t.Parallel()

		dir := t.TempDir()
		err := os.Mkdir(filepath.Join(dir, "subdir"), 0o755)
		must.NoError(t, err)

		handler := RootLevelAssetsHandler(dir)
		req := httptest.NewRequestWithContext(t.Context(), http.MethodGet, "/subdir", http.NoBody)
		w := httptest.NewRecorder()

		handler.ServeHTTP(w, req)

		test.EqOp(t, http.StatusNotFound, w.Code)
	})

	T.Run("blocks path traversal attempts", func(t *testing.T) {
		t.Parallel()

		dir := t.TempDir()
		handler := RootLevelAssetsHandler(dir)
		req := httptest.NewRequestWithContext(t.Context(), http.MethodGet, "/../etc/passwd", http.NoBody)
		w := httptest.NewRecorder()

		handler.ServeHTTP(w, req)

		test.EqOp(t, http.StatusNotFound, w.Code)
	})

	T.Run("blocks single-segment traversal", func(t *testing.T) {
		t.Parallel()

		dir := t.TempDir()
		handler := RootLevelAssetsHandler(dir)

		req := httptest.NewRequestWithContext(t.Context(), http.MethodGet, "/x", http.NoBody)
		req.URL.Path = "/.."
		w := httptest.NewRecorder()

		handler.ServeHTTP(w, req)

		test.EqOp(t, http.StatusNotFound, w.Code)
	})
}

func TestRootLevelAssetsHandler_paths(T *testing.T) {
	T.Parallel()

	const shell = "<title>app shell</title>"

	newAssets := func(t *testing.T) string {
		t.Helper()

		dir := t.TempDir()
		for name, content := range map[string]string{
			indexFile:           shell,
			"app.js":            "js",
			".env":              "SECRET=1",
			".git/config":       "[core]",
			"settings/page.txt": "nested",
		} {
			file := filepath.Join(dir, filepath.FromSlash(name))
			must.NoError(t, os.MkdirAll(filepath.Dir(file), 0o700))
			must.NoError(t, os.WriteFile(file, []byte(content), 0o600))
		}

		return dir
	}

	// get sets the path directly, so that one httptest would reject or clean
	// reaches the handler as it is.
	get := func(t *testing.T, handler http.Handler, urlPath string, header http.Header) *httptest.ResponseRecorder {
		t.Helper()

		req := httptest.NewRequestWithContext(t.Context(), http.MethodGet, "/", http.NoBody)
		req.URL.Path = urlPath
		if header != nil {
			req.Header = header
		}
		w := httptest.NewRecorder()
		handler.ServeHTTP(w, req)

		return w
	}

	for _, tc := range []struct {
		name         string
		path         string
		body         string
		fallbackBody string // empty means a 404 even with WithSPAFallback
	}{
		{name: "root", path: "/", body: shell, fallbackBody: shell},
		{name: "index by name", path: "/index.html", body: shell, fallbackBody: shell},
		{name: "existing file", path: "/app.js", body: "js", fallbackBody: "js"},
		{name: "existing file with its leading slash stripped", path: "app.js", body: "js", fallbackBody: "js"},
		{name: "empty path", path: ""},
		{name: "dotfile", path: "/.env"},
		{name: "dotfile with its leading slash stripped", path: ".env"},
		{name: "file in a dot directory", path: "/.git/config"},
		{name: "dot directory", path: "/.git"},
		{name: "dot segment in the middle", path: "/users/.git/config"},
		{name: "traversal", path: "/.."},
		{name: "nested traversal", path: "/users/../../etc/passwd"},
		{name: "missing file with an extension", path: "/missing.js"},
		{name: "nested file with an extension", path: "/settings/page.txt"},
		{name: "client-side route", path: "/login", fallbackBody: shell},
		{name: "nested client-side route", path: "/users/123", fallbackBody: shell},
		{name: "client-side route with a trailing slash", path: "/users/", fallbackBody: shell},
		{name: "client-side route sharing a directory's name", path: "/settings", fallbackBody: shell},
	} {
		T.Run(tc.name, func(t *testing.T) {
			t.Parallel()

			dir := newAssets(t)

			for _, mode := range []struct {
				name string
				body string
				opts []Option
			}{
				{name: "default", body: tc.body},
				{name: "with fallback", body: tc.fallbackBody, opts: []Option{WithSPAFallback()}},
			} {
				w := get(t, RootLevelAssetsHandler(dir, mode.opts...), tc.path, nil)

				if mode.body == "" {
					test.EqOp(t, http.StatusNotFound, w.Code, test.Sprint(mode.name))
					continue
				}

				test.EqOp(t, http.StatusOK, w.Code, test.Sprint(mode.name))
				test.EqOp(t, mode.body, w.Body.String(), test.Sprint(mode.name))
			}
		})
	}

	T.Run("the root answers a conditional request", func(t *testing.T) {
		t.Parallel()

		handler := RootLevelAssetsHandler(newAssets(t))

		first := get(t, handler, "/", nil)
		must.EqOp(t, http.StatusOK, first.Code)
		test.StrContains(t, first.Header().Get("Content-Type"), "text/html")
		lastModified := first.Header().Get("Last-Modified")
		must.NotEqOp(t, "", lastModified)

		second := get(t, handler, "/", http.Header{"If-Modified-Since": {lastModified}})
		test.EqOp(t, http.StatusNotModified, second.Code)
	})

	T.Run("a directory with no index.html is a 404", func(t *testing.T) {
		t.Parallel()

		handler := RootLevelAssetsHandler(t.TempDir(), WithSPAFallback())

		test.EqOp(t, http.StatusNotFound, get(t, handler, "/", nil).Code)
		test.EqOp(t, http.StatusNotFound, get(t, handler, "/login", nil).Code)
	})
}
