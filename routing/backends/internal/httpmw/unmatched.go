package httpmw

import (
	"net/http"
	"net/url"
	"path"
	"slices"
	"strings"
	"sync"
)

// Methods records the HTTP methods a backend has routes for, which is what it
// has to try to tell a wrong method from an unknown path. The zero value is
// ready to use.
type Methods struct {
	list []string
	mu   sync.RWMutex
}

// Add records method.
func (m *Methods) Add(method string) {
	m.mu.Lock()
	defer m.mu.Unlock()

	if !slices.Contains(m.list, method) {
		m.list = append(m.list, method)
		slices.Sort(m.list)
	}
}

// Refuse answers a request no route matched: 405 with an Allow header when the
// path has routes under other methods, 404 when it has none. serves reports
// whether a route matches the request's path under a method.
//
// Every backend answers through this rather than through its library, because
// the libraries disagree on both the status and the header.
func (m *Methods) Refuse(res http.ResponseWriter, req *http.Request, serves func(method string) bool) {
	m.mu.RLock()
	registered := slices.Clone(m.list)
	m.mu.RUnlock()

	var allowed []string

	for _, method := range registered {
		if serves(method) {
			allowed = append(allowed, method)
		}
	}

	if len(allowed) == 0 {
		http.NotFound(res, req)

		return
	}

	// A GET route serves HEAD.
	if slices.Contains(allowed, http.MethodGet) && !slices.Contains(allowed, http.MethodHead) {
		allowed = append(allowed, http.MethodHead)
		slices.Sort(allowed)
	}

	res.Header().Set("Allow", strings.Join(allowed, ", "))
	http.Error(res, http.StatusText(http.StatusMethodNotAllowed), http.StatusMethodNotAllowed)
}

// ExactPath builds a middleware that answers 404 to a path containing a doubled
// slash or a dot segment, instead of letting a router redirect it, tidy it, or
// match it with an empty or ".." parameter. An empty path is "/": see Rooted.
//
// The escaped path is what is checked, so an escaped slash or dot in a path
// value is left alone.
func ExactPath(next http.Handler) http.Handler {
	return http.HandlerFunc(func(res http.ResponseWriter, req *http.Request) {
		req = Rooted(req)

		if !isCleanPath(req.URL.EscapedPath()) {
			http.NotFound(res, req)

			return
		}

		next.ServeHTTP(res, req)
	})
}

// Rooted returns req, or a copy of it with the path "/" when its path is empty,
// which RFC 9110 has mean the same. A backend calls it again when it routes,
// because middleware such as http.StripPrefix can leave an empty path behind.
func Rooted(req *http.Request) *http.Request {
	if req.URL.Path != "" {
		return req
	}

	rooted := new(http.Request)
	*rooted = *req
	rooted.URL = new(url.URL)
	*rooted.URL = *req.URL
	rooted.URL.Path, rooted.URL.RawPath = "/", ""

	return rooted
}

// isCleanPath reports whether p is absolute and has no empty or dot segment. A
// trailing slash is not one: a route may be registered with it.
func isCleanPath(p string) bool {
	if p == "/" {
		return true
	}

	return strings.HasPrefix(p, "/") && !strings.Contains(p, "//") && path.Clean(p) == strings.TrimSuffix(p, "/")
}
