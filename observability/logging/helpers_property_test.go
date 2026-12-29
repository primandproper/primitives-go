package logging

import (
	"maps"
	"net/http"
	"net/url"
	"slices"
	"strings"
	"testing"

	"github.com/shoenig/test"
	"pgregory.net/rapid"
)

// querySecret marks every value a generated query carries, so a property can
// ask whether any of them survived without mistaking a one-character value for
// a substring of something else.
const querySecret = "qsecret"

// genQuery draws an arbitrary query: any number of parameters, any names, and
// one or more values each, every value carrying querySecret. A name that itself
// contains the marker is left out, because the property is about values and a
// name is exactly what is meant to be recorded.
func genQuery() *rapid.Generator[url.Values] {
	name := rapid.String().Filter(func(s string) bool { return !strings.Contains(s, querySecret) })
	value := rapid.Custom(func(rt *rapid.T) string { return querySecret + rapid.String().Draw(rt, "value") })

	return rapid.Custom(func(rt *rapid.T) url.Values {
		return rapid.MapOf(name, rapid.SliceOfN(value, 1, 4)).Draw(rt, "query")
	})
}

func TestProperty_ExtractRequestInfo_RecordsQueryKeysOnly(T *testing.T) {
	T.Parallel()

	rapid.Check(T, func(rt *rapid.T) {
		query := genQuery().Draw(rt, "query")
		req := &http.Request{Method: http.MethodGet, URL: &url.URL{Path: "/cb", RawQuery: query.Encode()}}

		info := ExtractRequestInfo(req, nil)

		want := slices.Sorted(maps.Keys(query))
		if len(want) == 0 {
			test.SliceEmpty(rt, info.QueryKeys)
		} else {
			test.Eq(rt, want, info.QueryKeys)
		}

		for _, key := range info.QueryKeys {
			test.StrNotContains(rt, key, querySecret)
		}
	})
}
