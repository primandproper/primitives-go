package http

import (
	"net/http"
	"net/url"
	"slices"
	"strings"
	"testing"

	"github.com/shoenig/test"
	"github.com/shoenig/test/must"
	"pgregory.net/rapid"
)

// propertyPartGen draws one part of a request. Short strings over a small
// alphabet make it common for two requests to differ only in where one part ends
// and the next begins, which is what the length prefixes are for. The alphabet
// has the characters an escaped path can be misread through.
func propertyPartGen() *rapid.Generator[string] {
	return rapid.OneOf(
		rapid.StringOfN(rapid.RuneFrom([]rune("ab/%2F:1")), 0, 4, -1),
		rapid.String(),
	)
}

// fingerprintedRequest is what a fingerprint covers. Path is the segments of the
// path, unescaped, since a segment may hold a slash and a joined path cannot say
// which slashes are its own.
type fingerprintedRequest struct {
	Method    string
	Principal string
	Body      string
	RawQuery  string
	Path      []string
}

func propertyRequestGen() *rapid.Generator[fingerprintedRequest] {
	return rapid.Custom(func(t *rapid.T) fingerprintedRequest {
		return fingerprintedRequest{
			Method:    rapid.SampledFrom([]string{http.MethodPost, http.MethodPut, http.MethodPatch, http.MethodDelete}).Draw(t, "method"),
			Path:      rapid.SliceOfN(propertyPartGen(), 1, 3).Draw(t, "path"),
			Principal: propertyPartGen().Draw(t, "principal"),
			Body:      propertyPartGen().Draw(t, "body"),
		}
	})
}

func (r *fingerprintedRequest) fingerprint(t *rapid.T) string {
	escaped := make([]string, len(r.Path))
	for i, segment := range r.Path {
		escaped[i] = url.PathEscape(segment)
	}

	target, err := url.Parse("https://example.com/" + strings.Join(escaped, "/"))
	must.NoError(t, err)

	target.RawQuery = r.RawQuery

	return string(fingerprint(&http.Request{Method: r.Method, URL: target}, r.Principal, []byte(r.Body)))
}

// TestProperty_Fingerprint_SeparatesRequests changes a few parts of a request, so
// that most pairs differ in one or two. Making the path one segment, with its slashes
// escaped, gives another route's path that decodes to the same one. Moving the
// boundary between path and principal leaves the two together spelling the same
// thing.
func TestProperty_Fingerprint_SeparatesRequests(T *testing.T) {
	T.Parallel()

	rapid.Check(T, func(t *rapid.T) {
		first := propertyRequestGen().Draw(t, "first")
		second := first

		for range rapid.IntRange(0, 3).Draw(t, "changes") {
			other := propertyRequestGen().Draw(t, "other")

			switch rapid.SampledFrom([]string{"method", "path", "separators", "boundary", "principal", "body"}).Draw(t, "part") {
			case "method":
				second.Method = other.Method
			case "path":
				second.Path = other.Path
			case "separators":
				second.Path = []string{strings.Join(second.Path, "/")}
			case "boundary":
				second.Path = slices.Clone(second.Path)
				second.Path[len(second.Path)-1] += second.Principal
				second.Principal = ""
			case "principal":
				second.Principal = other.Principal
			case "body":
				second.Body = other.Body
			}
		}

		same := first.Method == second.Method &&
			slices.Equal(first.Path, second.Path) &&
			first.Principal == second.Principal &&
			first.Body == second.Body

		test.EqOp(t, same, first.fingerprint(t) == second.fingerprint(t))
	})
}

// TestProperty_Fingerprint_IgnoresQueryOrder reorders a query's parameters. The
// fingerprint is documented to sort by key only, and the order of one key's
// values can mean something to a handler, so the values of a repeated key keep
// their order.
func TestProperty_Fingerprint_IgnoresQueryOrder(T *testing.T) {
	T.Parallel()

	rapid.Check(T, func(t *rapid.T) {
		keys := rapid.SliceOfN(rapid.OneOf(rapid.SampledFrom([]string{"a", "b", "c"}), rapid.String()), 0, 6).Draw(t, "keys")

		values := map[string][]string{}
		for _, key := range keys {
			values[key] = append(values[key], rapid.String().Draw(t, "value"))
		}

		// query writes the parameters in the order of keys.
		query := func(keys []string) string {
			next := map[string]int{}
			pairs := make([]string, len(keys))

			for i, key := range keys {
				pairs[i] = url.QueryEscape(key) + "=" + url.QueryEscape(values[key][next[key]])
				next[key]++
			}

			return strings.Join(pairs, "&")
		}

		first := propertyRequestGen().Draw(t, "request")
		second := first
		first.RawQuery = query(keys)
		second.RawQuery = query(rapid.Permutation(keys).Draw(t, "reordered"))

		test.EqOp(t, first.fingerprint(t), second.fingerprint(t))
	})
}
