package pathvalues

import (
	"testing"

	"github.com/shoenig/test"
)

func TestCanonical(T *testing.T) {
	T.Parallel()

	for escaped, expected := range map[string]string{
		"/":              "/",
		"/things/x":      "/things/x",
		"/th%69ngs/x":    "/things/x",
		"/caf%C3%A9/x":   "/café/x",
		"/caf%c3%a9/x":   "/café/x",
		"/a%20b":         "/a b",
		"/a+b":           "/a+b",
		"/a%2fb/c":       "/a%2Fb/c",
		"/a%252Fb":       "/a%252Fb",
		"/%7Bid%7D/*/{}": "/%7Bid%7D/%2A/%7B%7D",
		"/100%":          "/100%25",
		"/a%zz":          "/a%25zz",
	} {
		T.Run(escaped, func(t *testing.T) {
			t.Parallel()

			test.EqOp(t, expected, Canonical(escaped))
		})
	}
}

func TestCanonicalPattern(T *testing.T) {
	T.Parallel()

	for pattern, expected := range map[string]string{
		"/":                         "/",
		"/café/{id}":                "/café/{id}",
		"/caf%C3%A9/{id}":           "/café/{id}",
		"/{a%20b}/c%20d":            "/{a%20b}/c d",
		"/{id:[0-9]{4}}/100%":       "/{id:[0-9]{4}}/100%25",
		"/files/{name}.json":        "/files/{name}.json",
		"/static/*":                 "/static/*",
		"/%2A/%7Bid%7D":             "/%2A/%7Bid%7D",
		"/a}b":                      "/a%7Db",
		"/things%2Fx/{unclosed%20a": "/things%2Fx/{unclosed%20a",
	} {
		T.Run(pattern, func(t *testing.T) {
			t.Parallel()

			test.EqOp(t, expected, CanonicalPattern(pattern))
		})
	}
}
