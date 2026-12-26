package elasticsearch

import (
	"context"
	"encoding/json"
	"io"
	"net/http"
	"net/http/httptest"
	"slices"
	"strings"
	"testing"

	circuitbreakingmock "github.com/primandproper/primitives-go/v3/circuitbreaking/mock"
	cbnoop "github.com/primandproper/primitives-go/v3/circuitbreaking/noop"
	"github.com/primandproper/primitives-go/v3/identifiers"
	searchfilter "github.com/primandproper/primitives-go/v3/search/filter"
	"github.com/primandproper/primitives-go/v3/search/internal/filtertest"
	textsearch "github.com/primandproper/primitives-go/v3/search/text"

	"github.com/elastic/go-elasticsearch/v8/esapi"
	"github.com/shoenig/test"
	"github.com/shoenig/test/must"
)

func Test_renderFilter(T *testing.T) {
	T.Parallel()

	const mappings = `{"docs":{"mappings":{
		"dynamic":{"full_name":"dynamic","mapping":{"dynamic":{"type":"text","fields":{"keyword":{"type":"keyword","ignore_above":4}}}}},
		"exact":{"full_name":"exact","mapping":{"exact":{"type":"keyword"}}},
		"words":{"full_name":"words","mapping":{"words":{"type":"text"}}},
		"folded":{"full_name":"folded","mapping":{"folded":{"type":"keyword","normalizer":"lowercase"}}},
		"twice":{"full_name":"twice","mapping":{"twice":{"type":"text","fields":{"a":{"type":"keyword","ignore_above":4},"b":{"type":"keyword"}}}}},
		"count":{"full_name":"count","mapping":{"count":{"type":"long"}}},
		"double":{"full_name":"double","mapping":{"double":{"type":"double"}}},
		"float":{"full_name":"float","mapping":{"float":{"type":"float"}}},
		"half":{"full_name":"half","mapping":{"half":{"type":"half_float"}}},
		"scaled":{"full_name":"scaled","mapping":{"scaled":{"type":"scaled_float","scaling_factor":100,"fields":{"exact":{"type":"double"}}}}},
		"active":{"full_name":"active","mapping":{"active":{"type":"boolean"}}}
	}}}`

	for _, tc := range []struct {
		filter   searchfilter.Filter
		name     string
		want     string // empty for a filter that is refused
		mappings string
	}{
		{name: "analyzed string", filter: searchfilter.Eq("dynamic", "a"), want: `{"terms":{"dynamic.keyword":["a"]}}`},
		{name: "keyword", filter: searchfilter.Eq("exact", "a"), want: `{"terms":{"exact":["a"]}}`},
		{name: "number", filter: searchfilter.In("count", 1, 2), want: `{"terms":{"count":[1,2]}}`},
		{name: "integer only a long holds", filter: searchfilter.Eq("count", int64(1<<53+1)), want: `{"terms":{"count":[9007199254740993]}}`},
		{name: "fraction against a double", filter: searchfilter.Eq("double", 2.10000001), want: `{"terms":{"double":[2.10000001]}}`},
		{name: "last integer a double tells apart", filter: searchfilter.Eq("double", 1<<53-1), want: `{"terms":{"double":[9007199254740991]}}`},
		{name: "fraction against a float", filter: searchfilter.In("float", 2.1, -0.5), want: `{"terms":{"float":[2.1,-0.5]}}`},
		{name: "last integers a float tells apart", filter: searchfilter.In("float", 1<<24-1, 1-1<<24), want: `{"terms":{"float":[16777215,-16777215]}}`},
		{name: "a subfield that does not round", filter: searchfilter.Eq("scaled", 2.555), want: `{"terms":{"scaled.exact":[2.555]}}`},
		{name: "boolean", filter: searchfilter.Eq("active", true), want: `{"terms":{"active":[true]}}`},
		{name: "unmapped", filter: searchfilter.Eq("nothing", "a"), want: `{"terms":{"nothing":["a"]}}`},
		{name: "a subfield that holds all of the values", filter: searchfilter.In("twice", "abcde", "a"), want: `{"terms":{"twice.b":["abcde","a"]}}`},
		{
			name:   "combinations",
			filter: searchfilter.And(searchfilter.Eq("count", 1), searchfilter.Not(searchfilter.Or(searchfilter.Eq("exact", "a"), searchfilter.Eq("active", false)))),
			want: `{"bool":{"filter":[{"terms":{"count":[1]}},{"bool":{"must_not":[
				{"bool":{"should":[{"terms":{"exact":["a"]}},{"terms":{"active":[false]}}],"minimum_should_match":1}}]}}]}}`,
		},
		{name: "analyzed string with nothing exact beside it", filter: searchfilter.Eq("words", "a")},
		{name: "normalized keyword", filter: searchfilter.Eq("folded", "a")},
		{name: "string past ignore_above", filter: searchfilter.Not(searchfilter.Eq("dynamic", "abcde"))},
		{name: "string past ignore_above in UTF-16", filter: searchfilter.Eq("dynamic", "😀😀😀")},
		{name: "fraction against an integer", filter: searchfilter.Eq("count", 2.5)},
		{name: "negated fraction against an integer", filter: searchfilter.Not(searchfilter.Eq("count", 2.5))},
		{name: "fraction among integers", filter: searchfilter.In("count", 2, 2.5)},
		{name: "integer a double rounds others to", filter: searchfilter.Eq("double", 1<<53)},
		{name: "integer a float rounds others to", filter: searchfilter.Eq("float", 1<<24)},
		{name: "negative integer a float rounds others to", filter: searchfilter.Eq("float", -1<<24)},
		{name: "fraction a float rounds", filter: searchfilter.Eq("float", 2.10000001)},
		{name: "number past the range of a float", filter: searchfilter.Eq("float", 1e300)},
		{name: "number against a half_float", filter: searchfilter.Eq("half", 1)},
		{name: "string against a number", filter: searchfilter.Eq("count", "1")},
		{name: "number against a string", filter: searchfilter.Eq("exact", 1)},
		{name: "values of two types", filter: searchfilter.In("exact", "a", 1)},
		{
			name: "alias over indices that disagree", filter: searchfilter.Eq("f", "a"),
			mappings: `{"one":{"mappings":{"f":{"mapping":{"f":{"type":"keyword"}}}}},
				"two":{"mappings":{"f":{"mapping":{"f":{"type":"text","fields":{"keyword":{"type":"keyword"}}}}}}}}`,
		},
		{
			name: "alias over indices that agree", filter: searchfilter.Eq("f", "a"), want: `{"terms":{"f":["a"]}}`,
			mappings: `{"one":{"mappings":{"f":{"mapping":{"f":{"type":"keyword"}}}}},"two":{"mappings":{"f":{"mapping":{"f":{"type":"keyword"}}}}},"three":{"mappings":{}}}`,
		},
	} {
		T.Run(tc.name, func(t *testing.T) {
			t.Parallel()

			if tc.mappings == "" {
				tc.mappings = mappings
			}

			expr, err := tc.filter.Expression()
			must.NoError(t, err)

			rendered, err := renderFilter(expr, []byte(tc.mappings))
			if tc.want == "" {
				test.ErrorIs(t, err, searchfilter.ErrUnsupportedFilter)
				return
			}
			must.NoError(t, err)

			got, err := json.Marshal(rendered)
			must.NoError(t, err)
			test.EqJSON(t, tc.want, string(got))
		})
	}
}

func TestIndexManager_Search_Filter(T *testing.T) {
	T.Parallel()

	const mappings = `{"test":{"mappings":{"tenant_id":{"full_name":"tenant_id","mapping":{"tenant_id":{"type":"keyword"}}}}}}`

	for _, tc := range []struct {
		wantErr      error
		filter       searchfilter.Filter
		name         string
		mappings     string
		status       int
		wantRequests int
		failures     int
		fails        bool
	}{
		{name: "sends the filter beside the query", filter: searchfilter.Eq("tenant_id", "a"), mappings: mappings, wantRequests: 2},
		{name: "an invalid filter sends nothing", filter: searchfilter.Eq("tenant id", "a"), fails: true, wantErr: searchfilter.ErrInvalidFilter},
		{name: "an unsupported filter does not search", filter: searchfilter.Eq("tenant_id", 1), mappings: mappings, wantRequests: 1, fails: true, wantErr: searchfilter.ErrUnsupportedFilter},
		{name: "an unreadable mapping does not search", filter: searchfilter.Eq("tenant_id", "a"), mappings: `{`, wantRequests: 1, fails: true},
		{name: "a refused mapping does not search", filter: searchfilter.Eq("tenant_id", "a"), mappings: `{}`, status: http.StatusForbidden, wantRequests: 1, fails: true, failures: 1},
	} {
		T.Run(tc.name, func(t *testing.T) {
			t.Parallel()

			var bodies []string
			server := httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
				body, _ := io.ReadAll(r.Body)
				bodies = append(bodies, string(body))

				w.Header().Set("Content-Type", "application/json")
				w.Header().Set("X-Elastic-Product", "Elasticsearch")
				if strings.Contains(r.URL.Path, "/_mapping/field/tenant_id") {
					if tc.status != 0 {
						w.WriteHeader(tc.status)
					}
					_, _ = w.Write([]byte(tc.mappings))
					return
				}
				_, _ = w.Write([]byte(`{"hits":{"total":{"value":0},"hits":[]}}`))
			}))
			t.Cleanup(server.Close)

			cb := &circuitbreakingmock.CircuitBreakerMock{
				CannotProceedFunc: func() bool { return false },
				SucceededFunc:     func() {},
				FailedFunc:        func() {},
			}
			im, _ := buildTestIndexManagerWithServer(t, server, cb)

			_, err := im.Search(t.Context(), textsearch.SearchRequest{Query: "q", Limit: 5, Filter: tc.filter})
			test.EqOp(t, tc.fails, err != nil)
			if tc.wantErr != nil {
				test.ErrorIs(t, err, tc.wantErr)
			}

			must.SliceLen(t, tc.wantRequests, bodies)
			if !tc.fails {
				test.EqJSON(t, `{"from":0,"size":5,"query":{"bool":{
					"must":{"multi_match":{"query":"q","type":"best_fields","fields":["*"]}},
					"filter":{"terms":{"tenant_id":["a"]}}}}}`, bodies[1])
			}

			test.SliceLen(t, tc.failures, cb.FailedCalls())
			test.SliceLen(t, 1-tc.failures, cb.SucceededCalls())
		})
	}
}

// runFilterTests runs what needs a real Elasticsearch, at cfg.
func runFilterTests(t *testing.T, cfg *Config) {
	t.Helper()

	t.Run("filters", func(t *testing.T) {
		t.Parallel()

		im, err := NewIndexManager[filtertest.Document](t.Context(), cfg, "filters_"+identifiers.New(), cbnoop.NewCircuitBreaker())
		must.NoError(t, err)

		// Before anything is indexed, no field is mapped.
		empty, err := im.Search(t.Context(), textsearch.SearchRequest{Query: filtertest.Query, Filter: searchfilter.Eq("tenant_id", "a")})
		must.NoError(t, err)
		test.SliceEmpty(t, empty.Hits)

		for _, document := range filtertest.Documents() {
			must.NoError(t, im.Index(t.Context(), document.ID, document))
		}
		refreshed, err := esapi.IndicesRefreshRequest{Index: []string{im.indexName}}.Do(t.Context(), im.esClient)
		must.NoError(t, err)
		must.NoError(t, refreshed.Body.Close())
		must.False(t, refreshed.IsError())

		for _, tc := range filtertest.Cases() {
			t.Run(tc.Name, func(t *testing.T) {
				test.Eq(t, tc.WantIDs, searchAll(t, im, tc.Filter, len(tc.WantIDs)))
			})
		}
	})
}

// runRoundedFilterTests covers numbers that the dynamic mapping of a real
// Elasticsearch, at cfg, rounds as it indexes them.
func runRoundedFilterTests(t *testing.T, cfg *Config) {
	t.Helper()

	for _, tc := range []*struct {
		name   string
		scores []float64
		filter float64
	}{
		{name: "a fraction in a field first seen whole", scores: []float64{2, 2.5}, filter: 2.5},
		{name: "an integer past the precision of a float", scores: []float64{0.5, 1<<24 + 1}, filter: 1 << 24},
	} {
		t.Run(tc.name, func(t *testing.T) {
			t.Parallel()

			im, err := NewIndexManager[filtertest.Document](t.Context(), cfg, "rounded_"+identifiers.New(), cbnoop.NewCircuitBreaker())
			must.NoError(t, err)

			for _, score := range tc.scores {
				id := identifiers.New()
				must.NoError(t, im.Index(t.Context(), id, &filtertest.Document{ID: id, Body: filtertest.Query, Score: score}))
			}

			for _, filter := range []searchfilter.Filter{searchfilter.Eq("score", tc.filter), searchfilter.Not(searchfilter.Eq("score", tc.filter))} {
				_, err = im.Search(t.Context(), textsearch.SearchRequest{Query: filtertest.Query, Filter: filter})
				test.ErrorIs(t, err, searchfilter.ErrUnsupportedFilter)
			}
		})
	}
}

// searchAll walks every page of a search, two at a time, and returns the IDs it
// found in order. It fails if a page before the last is short, or if the walk is
// longer than want hits need.
func searchAll(t *testing.T, index textsearch.IndexSearcher[filtertest.Document], filter searchfilter.Filter, want int) []string {
	t.Helper()

	const limit = 2

	var got []string
	req := textsearch.SearchRequest{Query: filtertest.Query, Filter: filter, Limit: limit}
	for pages := 0; ; pages++ {
		must.LessEq(t, want/limit, pages, must.Sprint("too many pages"))

		results, err := index.Search(context.WithoutCancel(t.Context()), req)
		must.NoError(t, err)
		for _, hit := range results.Hits {
			got = append(got, hit.ID)
		}

		if results.Done() {
			break
		}
		must.SliceLen(t, limit, results.Hits)
		req.Cursor = results.NextCursor
	}
	slices.Sort(got)

	return got
}
