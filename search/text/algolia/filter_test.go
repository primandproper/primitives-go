package algolia

import (
	"encoding/json"
	"fmt"
	"io"
	"net/http"
	"net/url"
	"slices"
	"strconv"
	"strings"
	"testing"

	circuitbreakingmock "github.com/primandproper/primitives-go/v3/circuitbreaking/mock"
	cbnoop "github.com/primandproper/primitives-go/v3/circuitbreaking/noop"
	platformerrors "github.com/primandproper/primitives-go/v3/errors"
	"github.com/primandproper/primitives-go/v3/observability"
	searchfilter "github.com/primandproper/primitives-go/v3/search/filter"
	"github.com/primandproper/primitives-go/v3/search/internal/filtertest"
	textsearch "github.com/primandproper/primitives-go/v3/search/text"

	algoliasearch "github.com/algolia/algoliasearch-client-go/v3/algolia/search"
	"github.com/shoenig/test"
	"github.com/shoenig/test/must"
)

func Test_renderFilter(T *testing.T) {
	T.Parallel()

	eq, in, and, or, not := searchfilter.Eq, searchfilter.In, searchfilter.And, searchfilter.Or, searchfilter.Not

	for _, tc := range []struct {
		filter     searchfilter.Filter
		name, want string
	}{
		{name: "string", filter: eq("f", "a b"), want: `f:"a b"`},
		{name: "string with a double quote", filter: eq("f", `x" OR g:"y`), want: `f:"x\" OR g:\"y"`},
		{name: "boolean", filter: eq("f", false), want: `f:false`},
		{name: "integer", filter: eq("f", -2), want: `f = -2`},
		{name: "float", filter: eq("f", 1e-7), want: `f = 0.0000001`},
		{name: "document ID", filter: eq("id", "1"), want: `objectID:"1"`},
		{name: "in", filter: in("f", "a", "b"), want: `(f:"a" OR f:"b")`},
		{name: "not in", filter: not(in("f", "a", "b")), want: `NOT f:"a" AND NOT f:"b"`},
		{name: "or inside and", filter: and(eq("t", "a"), or(eq("f", "a"), eq("g", "b"))), want: `t:"a" AND (f:"a" OR g:"b")`},
		{name: "and inside or", filter: or(eq("t", "a"), and(eq("f", "a"), eq("g", "b"))), want: `(t:"a" OR f:"a") AND (t:"a" OR g:"b")`},
		{name: "not and", filter: not(and(eq("f", "a"), not(eq("g", "b")))), want: `(NOT f:"a" OR g:"b")`},
	} {
		T.Run(tc.name, func(t *testing.T) {
			t.Parallel()

			got, err := renderFilter(tc.filter)
			must.NoError(t, err)
			test.EqOp(t, tc.want, got)
		})
	}

	many := make([]any, maxFilterConditions+1)
	for n := range many {
		many[n] = n
	}
	exponential := make([]searchfilter.Filter, 64)
	for n := range exponential {
		exponential[n] = and(eq("f", n), eq("g", n))
	}

	for name, f := range map[string]searchfilter.Filter{
		"or of a string and a number": or(eq("f", "a"), eq("g", 1)),
		"in of a string and a number": in("f", "a", 1),
		"empty string":                eq("f", ""),
		"leading hyphen":              eq("f", "-a"),
		"backslash":                   eq("f", `a\`),
		"integer past 2^53":           eq("f", int64(maxExactInteger)+1),
		"too many values":             in("f", many...),
		"too many negated values":     not(in("f", many...)),
		"exponential rewrite":         or(exponential...),
	} {
		T.Run("refuses "+name, func(t *testing.T) {
			t.Parallel()

			_, err := renderFilter(f)
			test.ErrorIs(t, err, searchfilter.ErrUnsupportedFilter)
		})
	}
}

func TestIndexManager_Search_RefusesAFilterBeforeSending(T *testing.T) {
	T.Parallel()

	for _, tc := range []struct {
		wantErr error
		filter  searchfilter.Filter
		name    string
	}{
		{name: "invalid", filter: searchfilter.Eq("tenant id", "a"), wantErr: searchfilter.ErrInvalidFilter},
		{name: "unsupported", filter: searchfilter.Eq("tenant_id", ""), wantErr: searchfilter.ErrUnsupportedFilter},
	} {
		T.Run(tc.name, func(t *testing.T) {
			t.Parallel()

			cb := &circuitbreakingmock.CircuitBreakerMock{
				CannotProceedFunc: func() bool { return false },
				SucceededFunc:     func() {},
			}
			im, _ := buildTestIndexManagerWithMockServer(t, http.HandlerFunc(func(http.ResponseWriter, *http.Request) {
				t.Error("a search was sent")
			}), cb)

			_, err := im.Search(t.Context(), textsearch.SearchRequest{Query: "q", Filter: tc.filter})
			test.ErrorIs(t, err, tc.wantErr)
			test.SliceLen(t, 1, cb.SucceededCalls())
		})
	}
}

// TestIndexManager_Search_Filters runs the shared table. There is no Algolia to run
// in a container, so what answers is fakeAlgolia, which holds filters to the
// grammar Algolia documents.
func TestIndexManager_Search_Filters(T *testing.T) {
	T.Parallel()

	instruments, err := textsearch.NewInstruments(serviceName, "test", nil)
	must.NoError(T, err)

	im := &IndexManager[filtertest.Document]{
		o11y:           observability.NewRecordingObserver(),
		circuitBreaker: cbnoop.NewCircuitBreaker(),
		instruments:    instruments,
		client: algoliasearch.NewClientWithConfig(algoliasearch.Configuration{
			AppID: "fake", APIKey: "fake", Hosts: []string{"localhost"}, Requester: &testRequester{handler: fakeAlgolia(T)},
		}).InitIndex("test"),
	}

	for _, tc := range filtertest.Cases() {
		T.Run(tc.Name, func(t *testing.T) {
			t.Parallel()

			const limit = 2

			var got []string
			req := textsearch.SearchRequest{Query: filtertest.Query, Filter: tc.Filter, Limit: limit}
			for {
				results, searchErr := im.Search(t.Context(), req)
				if tc.MixesTypes {
					test.ErrorIs(t, searchErr, searchfilter.ErrUnsupportedFilter)
					return
				}
				must.NoError(t, searchErr)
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
			test.Eq(t, tc.WantIDs, got)
		})
	}
}

// fakeAlgolia answers searches over the shared documents.
func fakeAlgolia(tb testing.TB) http.Handler {
	tb.Helper()

	var records []map[string]any
	for _, document := range filtertest.Documents() {
		raw, err := json.Marshal(document)
		must.NoError(tb, err)
		var record map[string]any
		must.NoError(tb, json.Unmarshal(raw, &record))
		record[objectIDKey] = record[idKey]
		delete(record, idKey)
		records = append(records, record)
	}

	return http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		var body struct {
			Params string `json:"params"`
		}
		raw, _ := io.ReadAll(r.Body)
		_ = json.Unmarshal(raw, &body)
		params, _ := url.ParseQuery(body.Params)
		page, _ := strconv.Atoi(params.Get("page"))
		size, _ := strconv.Atoi(params.Get("hitsPerPage"))

		hits := []map[string]any{}
		for _, record := range records {
			matched, err := matchesFilters(params.Get("filters"), record)
			if err != nil {
				w.WriteHeader(http.StatusBadRequest)
				_ = json.NewEncoder(w).Encode(map[string]any{"message": err.Error(), "status": http.StatusBadRequest})
				return
			}
			if matched {
				hits = append(hits, record)
			}
		}

		total := len(hits)
		_ = json.NewEncoder(w).Encode(map[string]any{
			"hits": hits[min(page*size, total):min((page+1)*size, total)], "page": page, "hitsPerPage": size,
			"nbHits": total, "nbPages": (total + size - 1) / size,
		})
	})
}

// matchesFilters evaluates Algolia's filters syntax against one record, and refuses
// what its documentation says is unsupported: an AND inside parentheses, a NOT on a
// group, and an OR of numeric with other conditions.
func matchesFilters(filters string, record map[string]any) (bool, error) {
	if filters == "" {
		return true, nil
	}

	matched := true
	for rest := filters; ; {
		group := strings.HasPrefix(rest, "(")
		rest = strings.TrimPrefix(rest, "(")

		var anyHeld, firstNumeric bool
		for n := 0; ; n++ {
			held, numeric, tail, err := matchesCondition(rest, record)
			if err != nil {
				return false, err
			}
			if n == 0 {
				firstNumeric = numeric
			} else if numeric != firstNumeric {
				return false, platformerrors.New("filter types mixed in an OR")
			}
			anyHeld, rest = anyHeld || held, tail

			var more bool
			if rest, more = strings.CutPrefix(rest, " OR "); !more {
				break
			} else if !group {
				return false, platformerrors.New("OR outside parentheses")
			}
		}

		if group {
			var closed bool
			if rest, closed = strings.CutPrefix(rest, ")"); !closed {
				return false, fmt.Errorf("expected ) at %q", rest)
			}
		}

		matched = matched && anyHeld
		if rest == "" {
			return matched, nil
		}

		var more bool
		if rest, more = strings.CutPrefix(rest, " AND "); !more {
			return false, fmt.Errorf("expected AND at %q", rest)
		}
	}
}

func matchesCondition(in string, record map[string]any) (held, numeric bool, rest string, err error) {
	in, negated := strings.CutPrefix(in, "NOT ")

	end := strings.IndexAny(in, ": ")
	if end < 1 || strings.Contains(in[:end], "(") {
		return false, false, "", fmt.Errorf("expected a condition at %q", in)
	}
	field, rest := in[:end], in[end:]

	var want string
	if tail, ok := strings.CutPrefix(rest, " = "); ok {
		numeric = true
		want, rest = untilDelimiter(tail)
	} else if tail, ok = strings.CutPrefix(rest, `:"`); ok {
		for want = ""; ; {
			stop := strings.IndexAny(tail, `"\`)
			if stop < 0 {
				return false, false, "", platformerrors.New("unterminated string")
			}
			want += tail[:stop]
			if tail[stop] == '"' {
				rest = tail[stop+1:]
				break
			}
			want += tail[stop+1 : stop+2]
			tail = tail[stop+2:]
		}
	} else {
		want, rest = untilDelimiter(rest[1:])
	}

	values, ok := record[field].([]any)
	if !ok && record[field] != nil {
		values = []any{record[field]}
	}
	for _, value := range values {
		switch v := value.(type) {
		case float64:
			held = held || (numeric && strconv.FormatFloat(v, 'f', -1, 64) == want)
		default:
			held = held || (!numeric && strings.EqualFold(fmt.Sprint(v), want))
		}
	}

	return held != negated, numeric, rest, nil
}

func untilDelimiter(s string) (token, rest string) {
	if end := strings.IndexAny(s, " )"); end >= 0 {
		return s[:end], s[end:]
	}

	return s, ""
}
