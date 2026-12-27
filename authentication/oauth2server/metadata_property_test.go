package oauth2server

import (
	"net/url"
	"strings"
	"testing"

	"github.com/shoenig/test"
	"github.com/shoenig/test/must"
	"pgregory.net/rapid"
)

// checkWellKnownLocation checks the shape RFC 8414 §3.1 and RFC 9728 §3.1 share:
// the identifier, with the well-known path inserted between its host and its own
// path, and a trailing slash on that path removed.
func checkWellKnownLocation(t *rapid.T, identifier, wellKnownPath string) {
	location, path := wellKnownLocation(identifier, wellKnownPath)

	want, err := url.Parse(identifier)
	must.NoError(t, err)

	got, err := url.Parse(location)
	must.NoError(t, err)

	test.EqOp(t, want.Scheme, got.Scheme)
	test.EqOp(t, want.Host, got.Host)
	test.EqOp(t, want.User.String(), got.User.String())
	test.EqOp(t, wellKnownPath+strings.TrimSuffix(want.EscapedPath(), "/"), got.EscapedPath())
	test.EqOp(t, want.RawQuery, got.RawQuery)
	test.StrNotContains(t, location, "#")

	test.EqOp(t, got.EscapedPath(), path)
}

// identifierPaths generates a path spelled in characters a URL may hold, percent
// escapes and repeated slashes included.
func identifierPaths() *rapid.Generator[string] {
	return rapid.StringMatching(`(/([a-zA-Z0-9.~_:@!$&'()*+,;=-]|%[0-9A-Fa-f]{2}){0,5}){0,4}`)
}

func TestProperty_WellKnownLocation_Issuer(T *testing.T) {
	T.Parallel()

	rapid.Check(T, func(t *rapid.T) {
		// Whatever normalizeIssuer lets through is a valid issuer, so the
		// candidates include spellings it should refuse.
		candidate := rapid.StringMatching(`(https|HTTPS|http)://(u@)?`).Draw(t, "scheme") +
			rapid.SampledFrom([]string{"auth.example", "AUTH.example", "localhost", "127.0.0.1", "[::1]", "a", "", ""}).Draw(t, "host") +
			rapid.SampledFrom([]string{"", ":443", ":8080"}).Draw(t, "port") +
			identifierPaths().Draw(t, "path") +
			rapid.SampledFrom([]string{"", "", "", "é", " ", "?", "?a=1", "#", "#f", "?#"}).Draw(t, "suffix")

		issuer, err := normalizeIssuer(candidate)
		if err != nil {
			test.ErrorIs(t, err, ErrInvalidIssuer)

			return
		}

		checkWellKnownLocation(t, issuer, PathAuthorizationServerMetadata)

		// RFC 8414 §2: an https URL with a host, and no query or fragment. An
		// endpoint is the issuer with a path appended, which a "?" would swallow.
		parsed, err := url.Parse(issuer)
		must.NoError(t, err)
		test.NotEq(t, "", parsed.Hostname())
		test.StrNotContains(t, issuer, "?")
		test.StrNotContains(t, issuer, "#")
	})
}

func TestProperty_WellKnownLocation_Resource(T *testing.T) {
	T.Parallel()

	rapid.Check(T, func(t *rapid.T) {
		// RFC 9728 §1.2: an https URL with no fragment, which may have a query.
		// NewResourceMetadata accepts any string, so this is the RFC's idea of
		// valid and not the package's.
		resource := rapid.StringMatching(`https://[a-z0-9]{1,8}(\.[a-z]{2,5}){0,2}(:[1-9][0-9]{0,3})?`).Draw(t, "origin") +
			identifierPaths().Draw(t, "path") +
			rapid.StringMatching(`(\?([a-z0-9=&/?:@]|%[0-9A-Fa-f]{2}){1,8})?`).Draw(t, "query")

		checkWellKnownLocation(t, resource, PathProtectedResourceMetadata)
	})
}
