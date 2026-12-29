package grpc

import (
	"math"
	"net/http"
	"net/http/httptest"
	"net/url"
	"strconv"
	"testing"
	"time"

	platformerrors "github.com/primandproper/primitives-go/v3/errors"
	"github.com/primandproper/primitives-go/v3/filtering"
	"github.com/primandproper/primitives-go/v3/filtering/filteringpb"

	"github.com/shoenig/test"
	"github.com/shoenig/test/must"
	"google.golang.org/protobuf/types/known/timestamppb"
)

// queryParams spells a wire message as the query string an HTTP client would
// send for the same request, so that a case is written once and cannot say
// something different to each transport.
//
// It does not go through filtering.QueryFilter and ToValues: the page size
// would be narrowed to a uint16 on the way, and values that do not fit are what
// this has to carry.
func queryParams(in *filteringpb.QueryFilter) url.Values {
	v := url.Values{}

	if in.SortBy != nil {
		v.Set(filtering.QueryKeySortBy, in.GetSortBy())
	}

	if in.Cursor != nil {
		v.Set(filtering.QueryKeyCursor, in.GetCursor())
	}

	if in.IncludeArchived != nil {
		v.Set(filtering.QueryKeyIncludeArchived, strconv.FormatBool(in.GetIncludeArchived()))
	}

	if in.MaxResponseSize != nil {
		v.Set(filtering.QueryKeyLimit, strconv.FormatUint(uint64(in.GetMaxResponseSize()), 10))
	}

	for key, ts := range map[string]*timestamppb.Timestamp{
		filtering.QueryKeyCreatedAfter:  in.GetCreatedAfter(),
		filtering.QueryKeyCreatedBefore: in.GetCreatedBefore(),
		filtering.QueryKeyUpdatedAfter:  in.GetUpdatedAfter(),
		filtering.QueryKeyUpdatedBefore: in.GetUpdatedBefore(),
	} {
		if ts != nil {
			v.Set(key, ts.AsTime().Format(time.RFC3339Nano))
		}
	}

	return v
}

// The same request has to produce the same filter whichever transport carried
// it, archive decision included.
func TestTransportParity(T *testing.T) {
	T.Parallel()

	testCases := map[string]struct {
		in *filteringpb.QueryFilter
		// expected is the filter under ArchivedAllowed. Under ArchivedDenied it
		// is the same one with IncludeArchived absent.
		expected     *filtering.QueryFilter
		unrecognized bool
	}{
		"absent": {
			expected: filtering.DefaultQueryFilter(),
		},
		"empty": {
			in:       &filteringpb.QueryFilter{},
			expected: filtering.DefaultQueryFilter(),
		},
		"every field": {
			in:       ToProto(fullQueryFilter()),
			expected: fullQueryFilter(),
		},
		"archived requested": {
			in: &filteringpb.QueryFilter{IncludeArchived: new(true)},
			expected: &filtering.QueryFilter{
				MaxResponseSize: new(uint16(filtering.DefaultQueryFilterLimit)),
				SortBy:          filtering.SortAscending,
				IncludeArchived: new(true),
			},
		},
		"archived declined": {
			in: &filteringpb.QueryFilter{IncludeArchived: new(false)},
			expected: &filtering.QueryFilter{
				MaxResponseSize: new(uint16(filtering.DefaultQueryFilterLimit)),
				SortBy:          filtering.SortAscending,
				IncludeArchived: new(false),
			},
		},
		"page size of zero": {
			in:       &filteringpb.QueryFilter{MaxResponseSize: new(uint32(0))},
			expected: filtering.DefaultQueryFilter(),
		},
		"page size just above the ceiling": {
			in: &filteringpb.QueryFilter{MaxResponseSize: new(uint32(filtering.MaxQueryFilterLimit) + 1)},
			expected: &filtering.QueryFilter{
				MaxResponseSize: new(filtering.MaxQueryFilterLimit),
				SortBy:          filtering.SortAscending,
			},
		},
		// Wraps to 0 if narrowed first, which would then become the default.
		"page size that wraps to zero": {
			in: &filteringpb.QueryFilter{MaxResponseSize: new(uint32(math.MaxUint16 + 1))},
			expected: &filtering.QueryFilter{
				MaxResponseSize: new(filtering.MaxQueryFilterLimit),
				SortBy:          filtering.SortAscending,
			},
		},
		// Wraps to 10 if narrowed first, which is under the ceiling.
		"page size that wraps to a small one": {
			in: &filteringpb.QueryFilter{MaxResponseSize: new(uint32(math.MaxUint16 + 11))},
			expected: &filtering.QueryFilter{
				MaxResponseSize: new(filtering.MaxQueryFilterLimit),
				SortBy:          filtering.SortAscending,
			},
		},
		"sort direction in another case": {
			in: &filteringpb.QueryFilter{SortBy: new("DESC")},
			expected: &filtering.QueryFilter{
				MaxResponseSize: new(uint16(filtering.DefaultQueryFilterLimit)),
				SortBy:          filtering.SortDescending,
			},
		},
		"unrecognized sort direction alongside an archive request": {
			in: &filteringpb.QueryFilter{SortBy: new("sideways"), IncludeArchived: new(true)},
			expected: &filtering.QueryFilter{
				MaxResponseSize: new(uint16(filtering.DefaultQueryFilterLimit)),
				SortBy:          filtering.SortAscending,
				IncludeArchived: new(true),
			},
			unrecognized: true,
		},
	}

	decisions := map[string]filtering.ArchiveDecision{
		"allowed": filtering.ArchivedAllowed,
		"denied":  filtering.ArchivedDenied,
	}

	for name, tc := range testCases {
		for decisionName, decision := range decisions {
			T.Run(name+", "+decisionName, func(t *testing.T) {
				t.Parallel()

				expected := *tc.expected
				if !decision.Allowed() {
					expected.IncludeArchived = nil
				}

				expectedCleared := !decision.Allowed() && tc.in.GetIncludeArchived()

				req := httptest.NewRequestWithContext(t.Context(), http.MethodGet, "/things", http.NoBody)
				if tc.in != nil {
					req.URL.RawQuery = queryParams(tc.in).Encode()
				}

				fromHTTP, httpCleared, httpErr := filtering.ExtractQueryFilterFromRequest(req, decision)
				fromGRPC, grpcCleared, grpcErr := QueryFilterFromProto(tc.in, decision)

				test.Eq(t, &expected, fromHTTP)
				test.Eq(t, fromHTTP, fromGRPC)

				test.EqOp(t, expectedCleared, httpCleared)
				test.EqOp(t, httpCleared, grpcCleared)

				if tc.unrecognized {
					test.ErrorIs(t, httpErr, platformerrors.ErrUnrecognizedInputValue)
					test.ErrorIs(t, grpcErr, platformerrors.ErrUnrecognizedInputValue)

					return
				}

				must.NoError(t, httpErr)
				must.NoError(t, grpcErr)
			})
		}
	}
}
