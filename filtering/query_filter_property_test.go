package filtering_test

import (
	"net/url"
	"strings"
	"testing"

	"github.com/primandproper/primitives-go/v3/filtering"
	"github.com/primandproper/primitives-go/v3/testutils/gen"

	"github.com/shoenig/test"
	"github.com/shoenig/test/must"
	"pgregory.net/rapid"
)

// asParsed is what the query-parameter transport documents a filter coming back
// as. It is the filter itself but for four things the transport says it does:
// an over-large page size clamps, a sort direction folds to lower case, an
// empty cursor is an absent one, and the archive decision is applied.
func asParsed(sent *filtering.QueryFilter, archived filtering.ArchiveDecision) *filtering.QueryFilter {
	want := *sent

	if want.MaxResponseSize != nil {
		want.MaxResponseSize = new(min(*want.MaxResponseSize, filtering.MaxQueryFilterLimit))
	}

	if want.SortBy != nil {
		want.SortBy = new(strings.ToLower(*want.SortBy))
	}

	if want.Cursor != nil && *want.Cursor == "" {
		want.Cursor = nil
	}

	if !archived.Allowed() {
		want.IncludeArchived = nil
	}

	return &want
}

// TestProperty_QueryFilter_ValuesRoundTrip checks FromParams(ToValues(f)) == f,
// by way of the encoded query string a client actually sends.
func TestProperty_QueryFilter_ValuesRoundTrip(T *testing.T) {
	T.Parallel()

	rapid.Check(T, func(t *rapid.T) {
		sent := gen.QueryFilter().Draw(t, "filter")
		archived := filtering.ArchivedIf(rapid.Bool().Draw(t, "archivedAllowed"))

		params, err := url.ParseQuery(sent.ToValues().Encode())
		must.NoError(t, err)

		got := &filtering.QueryFilter{}
		cleared, err := got.FromParams(params, archived)
		must.NoError(t, err)

		test.Eq(t, asParsed(sent, archived), got)

		requested := sent.IncludeArchived != nil && *sent.IncludeArchived
		test.EqOp(t, requested && !archived.Allowed(), cleared)
	})
}

// anyDirectionFilter is gen.QueryFilter with a sort direction that may also be
// one nobody recognizes, which Normalize reports and still normalizes.
func anyDirectionFilter() *rapid.Generator[*filtering.QueryFilter] {
	return rapid.Custom(func(t *rapid.T) *filtering.QueryFilter {
		qf := gen.QueryFilter().Draw(t, "filter")

		if rapid.Bool().Draw(t, "arbitraryDirection") {
			qf.SortBy = new(rapid.String().Draw(t, "sortBy"))
		}

		return qf
	})
}

func TestProperty_QueryFilter_NormalizeIdempotent(T *testing.T) {
	T.Parallel()

	rapid.Check(T, func(t *rapid.T) {
		qf := anyDirectionFilter().Draw(t, "filter")

		// The error reports what the caller sent, and the filter is normalized
		// regardless, so what matters is that the second pass has none.
		_ = qf.Normalize()

		once := *qf

		must.NoError(t, qf.Normalize())
		test.Eq(t, &once, qf)
	})
}

// TestProperty_QueryFilter_NormalizeWithinCeiling draws the ceiling as well as
// the filter, because a service may set MaxQueryFilterLimit to anything,
// including less than DefaultQueryFilterLimit.
//
//nolint:paralleltest // mutates the package-level page-size ceiling; must run serially
func TestProperty_QueryFilter_NormalizeWithinCeiling(t *testing.T) {
	original := filtering.MaxQueryFilterLimit
	t.Cleanup(func() { filtering.MaxQueryFilterLimit = original })

	rapid.Check(t, func(rt *rapid.T) {
		filtering.MaxQueryFilterLimit = rapid.OneOf(rapid.Just(original), rapid.Uint16()).Draw(rt, "ceiling")

		qf := anyDirectionFilter().Draw(rt, "filter")

		// Its error is an unrecognized direction, which leaves the page size
		// normalized all the same.
		_ = qf.Normalize()

		must.NotNil(rt, qf.MaxResponseSize)
		test.LessEq(rt, filtering.MaxQueryFilterLimit, *qf.MaxResponseSize)
	})
}
