package qdrant

import (
	"net/http"
	"strings"
	"testing"

	searchfilter "github.com/primandproper/primitives-go/v3/search/filter"
	"github.com/primandproper/primitives-go/v3/search/internal/telemetrytest"
	vectorsearch "github.com/primandproper/primitives-go/v3/search/vector"

	"github.com/shoenig/test"
	"github.com/shoenig/test/must"
)

func TestIndexManager_Query_KeepsTheFilterValuesOutOfTelemetry(T *testing.T) {
	T.Parallel()

	for _, tc := range []struct {
		stub    *qdrantStub
		name    string
		wantErr bool
	}{
		{name: "when it succeeds", stub: &qdrantStub{}},
		{name: "when qdrant rejects it", wantErr: true, stub: &qdrantStub{
			pointsSearchStatus: http.StatusBadRequest,
			pointsSearchBody:   `{"status":{"error":"bad match value alice@example.com"}}`,
		}},
	} {
		T.Run(tc.name, func(t *testing.T) {
			t.Parallel()

			idx := buildStubIndex(t, tc.stub, nil)
			capture := telemetrytest.New(t)
			idx.o11y = capture.Observer

			_, err := idx.Query(t.Context(), vectorsearch.QueryRequest{
				Embedding: []float32{1, 0, 0},
				Filter:    searchfilter.Eq("owner", telemetrytest.Email),
			})
			test.EqOp(t, tc.wantErr, err != nil)

			test.StrContains(t, capture.Spans(), "owner[1]")
			test.StrNotContains(t, capture.Spans(), "alice")
			test.StrNotContains(t, capture.Logs(), "alice")
			if tc.wantErr {
				test.StrContains(t, capture.Logs(), "bad match value [redacted]")
			}
		})
	}
}

func TestIndexManager_Query_BoundsQdrantsErrorText(t *testing.T) {
	t.Parallel()

	idx := buildStubIndex(t, &qdrantStub{
		pointsSearchStatus: http.StatusInternalServerError,
		pointsSearchBody:   strings.Repeat("x", 1<<20),
	}, nil)

	_, err := idx.Query(t.Context(), vectorsearch.QueryRequest{Embedding: []float32{1, 0, 0}})
	must.ErrorIs(t, err, ErrUnexpectedStatus)
	test.Less(t, 1024, len(err.Error()))
}

func Test_filterShape(T *testing.T) {
	T.Parallel()

	shape := func(t *testing.T, f searchfilter.Filter) string {
		t.Helper()

		expr, err := f.Expression()
		must.NoError(t, err)

		return filterShape(expr)
	}

	T.Run("has the operators, the fields and how many values", func(t *testing.T) {
		t.Parallel()

		test.EqOp(t, "and(a[1],not(b[3]),or(c[1],a[1]))", shape(t, searchfilter.And(
			searchfilter.Eq("a", "secret"),
			searchfilter.Not(searchfilter.In("b", 1, 2, 3)),
			searchfilter.Or(searchfilter.Eq("c", true), searchfilter.Eq("a", 1.5)),
		)))
	})

	T.Run("is bounded", func(t *testing.T) {
		t.Parallel()

		operands := make([]searchfilter.Filter, 1000)
		for n := range operands {
			operands[n] = searchfilter.Eq("field", n)
		}
		test.EqOp(t, maxFilterShapeBytes, len(shape(t, searchfilter.Or(operands...))))
	})
}
