package qdrant

import (
	"encoding/json"
	"net/http"
	"net/http/httptest"
	"slices"
	"testing"

	cbnoop "github.com/primandproper/primitives-go/v3/circuitbreaking/noop"
	"github.com/primandproper/primitives-go/v3/identifiers"
	searchfilter "github.com/primandproper/primitives-go/v3/search/filter"
	"github.com/primandproper/primitives-go/v3/search/internal/filtertest"
	vectorsearch "github.com/primandproper/primitives-go/v3/search/vector"

	"github.com/shoenig/test"
	"github.com/shoenig/test/must"
)

func Test_renderFilter(T *testing.T) {
	T.Parallel()

	for _, tc := range []struct {
		filter     searchfilter.Filter
		name, want string
	}{
		{name: "one string", filter: searchfilter.Eq("f", "a"), want: `{"must":[{"key":"f","match":{"value":"a"}}]}`},
		{name: "one float", filter: searchfilter.Eq("f", 1.5), want: `{"must":[{"key":"f","range":{"gte":1.5,"lte":1.5}}]}`},
		{name: "strings", filter: searchfilter.In("f", "a", "b"), want: `{"must":[{"key":"f","match":{"any":["a","b"]}}]}`},
		{
			name: "a list qdrant has no match for", filter: searchfilter.In("f", "a", 1),
			want: `{"must":[{"should":[{"key":"f","match":{"value":"a"}},{"key":"f","match":{"value":1}}]}]}`,
		},
		{
			name: "combinations", filter: searchfilter.And(searchfilter.Eq("f", true), searchfilter.Not(searchfilter.Or(searchfilter.Eq("g", 1)))),
			want: `{"must":[{"must":[{"key":"f","match":{"value":true}},{"must_not":[{"should":[{"key":"g","match":{"value":1}}]}]}]}]}`,
		},
	} {
		T.Run(tc.name, func(t *testing.T) {
			t.Parallel()

			expr, err := tc.filter.Expression()
			must.NoError(t, err)
			rendered, err := renderFilter(expr)
			must.NoError(t, err)
			got, err := json.Marshal(rendered)
			must.NoError(t, err)
			test.EqJSON(t, tc.want, string(got))
		})
	}
}

func TestIndexManager_Query_RefusesAnInvalidFilter(t *testing.T) {
	t.Parallel()

	srv := httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		if r.Method == http.MethodPost {
			t.Error("a search was sent")
		}
		_, _ = w.Write([]byte(collectionBody))
	}))
	t.Cleanup(srv.Close)

	idx, err := NewIndexManager[doc](t.Context(), &Config{BaseURL: srv.URL, Dimension: 3}, "test", cbnoop.NewCircuitBreaker())
	must.NoError(t, err)

	_, err = idx.Query(t.Context(), vectorsearch.QueryRequest{Embedding: []float32{1, 0, 0}, Filter: searchfilter.Eq("not a field", "a")})
	test.ErrorIs(t, err, searchfilter.ErrInvalidFilter)
}

// runFilterTests runs what needs a real qdrant, at cfg.
func runFilterTests(t *testing.T, cfg *Config) {
	t.Helper()

	t.Run("filters", func(t *testing.T) {
		t.Parallel()

		idx, err := NewIndexManager[filtertest.Document](t.Context(), cfg, "filters_"+identifiers.New(), cbnoop.NewCircuitBreaker())
		must.NoError(t, err)

		for _, document := range filtertest.Documents() {
			must.NoError(t, idx.Upsert(t.Context(), vectorsearch.Vector[filtertest.Document]{ID: document.ID, Embedding: []float32{1, 0, 0}, Metadata: document}))
		}

		for _, tc := range filtertest.Cases() {
			t.Run(tc.Name, func(t *testing.T) {
				results, queryErr := idx.Query(t.Context(), vectorsearch.QueryRequest{Embedding: []float32{1, 0, 0}, TopK: 100, Filter: tc.Filter})
				must.NoError(t, queryErr)

				var got []string
				for _, result := range results {
					got = append(got, result.ID)
				}
				slices.Sort(got)
				test.Eq(t, tc.WantIDs, got)
			})
		}

		t.Run("a page is full of the tenant's own", func(t *testing.T) {
			results, queryErr := idx.Query(t.Context(), vectorsearch.QueryRequest{Embedding: []float32{1, 0, 0}, TopK: 3, Filter: searchfilter.Eq("tenant_id", "a")})
			must.NoError(t, queryErr)
			must.SliceLen(t, 3, results)
			for _, result := range results {
				test.EqOp(t, "a", result.Metadata.TenantID)
			}
		})
	})
}
