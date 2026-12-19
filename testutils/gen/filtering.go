package gen

import (
	"strings"
	"time"

	"github.com/primandproper/primitives-go/v3/filtering"

	"pgregory.net/rapid"
)

// maxGeneratedUnixSeconds bounds generated instants to before the year 9999,
// the last year RFC 3339 can spell. A filter's times cross the wire in that
// format, so an instant past it is not one a client could have sent.
const maxGeneratedUnixSeconds = 253402300799

// Instant generates a UTC time.Time anywhere from the Unix epoch to the end of
// the year 9999, to the nanosecond.
//
// It is UTC because a decoded instant is: every wire format this module reads
// times from carries an offset, never a named location, so a generator that
// produced time.Local values would make every round trip fail on a difference
// no caller can observe.
func Instant() *rapid.Generator[time.Time] {
	return rapid.Custom(func(t *rapid.T) time.Time {
		sec := rapid.Int64Range(0, maxGeneratedUnixSeconds).Draw(t, "unixSeconds")
		nsec := rapid.Int64Range(0, int64(time.Second)-1).Draw(t, "nanoseconds")

		return time.Unix(sec, nsec).UTC()
	})
}

// SortDirection generates a sort direction a client might send: "asc" or
// "desc", in any letter case. Both parsers fold case, so the mixed-case forms
// are as legitimate as the canonical ones and are where a parser that forgot to
// fold would show it.
func SortDirection() *rapid.Generator[string] {
	return rapid.Custom(func(t *rapid.T) string {
		dir := rapid.SampledFrom([]string{"asc", "desc"}).Draw(t, "direction")

		upper := rapid.SliceOfN(rapid.Bool(), len(dir), len(dir)).Draw(t, "upper")

		var b strings.Builder
		for i, r := range dir {
			if upper[i] {
				b.WriteString(strings.ToUpper(string(r)))
			} else {
				b.WriteRune(r)
			}
		}

		return b.String()
	})
}

// QueryFilter generates a filtering.QueryFilter as a decoder hands it over,
// before Normalize: every field independently absent or present, a page size
// anywhere in uint16 (zero and over-the-ceiling included), a sort direction in
// any letter case, and arbitrary cursors and time windows. The windows are not
// required to be ordered — CreatedAfter may be later than CreatedBefore —
// because nothing stops a client sending that either.
//
// A present cursor may be the empty string, which the query-parameter
// transport cannot tell from an absent one; a round-trip property over that
// transport has to say which it means.
//
// What it does not produce is a sort direction that is neither "asc" nor
// "desc". That is an input error, which Normalize and FromParams report, and a
// property over valid filters should not have to filter it back out; a property
// about the error path draws its own.
func QueryFilter() *rapid.Generator[*filtering.QueryFilter] {
	return rapid.Custom(func(t *rapid.T) *filtering.QueryFilter {
		return &filtering.QueryFilter{
			SortBy:          rapid.Ptr(SortDirection(), true).Draw(t, "sortBy"),
			CreatedAfter:    rapid.Ptr(Instant(), true).Draw(t, "createdAfter"),
			CreatedBefore:   rapid.Ptr(Instant(), true).Draw(t, "createdBefore"),
			UpdatedAfter:    rapid.Ptr(Instant(), true).Draw(t, "updatedAfter"),
			UpdatedBefore:   rapid.Ptr(Instant(), true).Draw(t, "updatedBefore"),
			MaxResponseSize: rapid.Ptr(rapid.Uint16(), true).Draw(t, "maxResponseSize"),
			IncludeArchived: rapid.Ptr(rapid.Bool(), true).Draw(t, "includeArchived"),
			Cursor:          rapid.Ptr(rapid.String(), true).Draw(t, "cursor"),
		}
	})
}
