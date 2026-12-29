package searchpagination

import (
	"testing"

	"github.com/primandproper/primitives-go/v3/filtering"
	textsearch "github.com/primandproper/primitives-go/v3/search/text"
	"github.com/primandproper/primitives-go/v3/testutils/gen"

	"github.com/shoenig/test"
	"github.com/shoenig/test/must"
	"pgregory.net/rapid"
)

// TestProperty_NewResult_CarriesFilterAndCursor covers any page, cursor and
// filter: a nil page, a page holding nil rows, a cursor that is not valid
// UTF-8, and no filter at all included.
func TestProperty_NewResult_CarriesFilterAndCursor(T *testing.T) {
	T.Parallel()

	rapid.Check(T, func(t *rapid.T) {
		row := rapid.Custom(func(t *rapid.T) exampleRow {
			return exampleRow{ID: rapid.String().Draw(t, "id"), Name: rapid.String().Draw(t, "name")}
		})

		var data []*exampleRow
		if rapid.Bool().Draw(t, "hasData") {
			data = rapid.SliceOf(rapid.Ptr(row, true)).Draw(t, "data")
		}

		var filter *filtering.QueryFilter
		if rapid.Bool().Draw(t, "hasFilter") {
			filter = gen.QueryFilter().Draw(t, "filter")
		}

		next := textsearch.Cursor(rapid.OneOf(
			rapid.String(),
			rapid.Map(rapid.SliceOf(rapid.Byte()), func(b []byte) string { return string(b) }),
		).Draw(t, "next"))

		var previous string
		if filter != nil && filter.Cursor != nil {
			previous = *filter.Cursor
		}

		result := NewResult(data, next, filter)

		must.NotNil(t, result)
		test.Eq(t, data, result.Data)
		test.EqOp(t, string(next), result.Cursor)
		test.EqOp(t, previous, result.PreviousCursor)
		test.EqOp(t, filter, result.AppliedQueryFilter)
		test.False(t, result.CountsKnown)
	})
}
