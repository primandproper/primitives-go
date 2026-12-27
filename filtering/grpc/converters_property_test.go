package grpc

import (
	"testing"

	"github.com/primandproper/primitives-go/v3/filtering"
	"github.com/primandproper/primitives-go/v3/filtering/filteringpb"
	"github.com/primandproper/primitives-go/v3/testutils/gen"

	"github.com/shoenig/test"
	"github.com/shoenig/test/must"
	"google.golang.org/protobuf/proto"
	"pgregory.net/rapid"
)

// overTheWire marshals in and unmarshals it into out, so a round trip covers
// what a client and a server exchange and not only the message in memory.
func overTheWire(t *rapid.T, in, out proto.Message) {
	t.Helper()

	encoded, err := proto.Marshal(in)
	must.NoError(t, err)
	must.NoError(t, proto.Unmarshal(encoded, out))
}

// TestProperty_QueryFilter_ProtoRoundTrip checks that a filter comes back as
// itself, normalized and held to the archive decision, which is what
// QueryFilterFromProto documents doing to every filter it reads.
func TestProperty_QueryFilter_ProtoRoundTrip(T *testing.T) {
	T.Parallel()

	rapid.Check(T, func(t *rapid.T) {
		sent := gen.QueryFilter().Draw(t, "filter")
		archived := filtering.ArchivedIf(rapid.Bool().Draw(t, "archivedAllowed"))

		want := *sent
		must.NoError(t, want.Normalize())

		if !archived.Allowed() {
			want.IncludeArchived = nil
		}

		var message filteringpb.QueryFilter
		overTheWire(t, ToProto(sent), &message)

		got, cleared, err := QueryFilterFromProto(&message, archived)
		must.NoError(t, err)

		test.Eq(t, &want, got)

		requested := sent.IncludeArchived != nil && *sent.IncludeArchived
		test.EqOp(t, requested && !archived.Allowed(), cleared)
	})
}

// pagination generates the response half as a store fills it in. Every field is
// independent of the others, so the applied filter may be absent and the counts
// may be set on a page that says they are unknown; the converters promise to
// carry both across as they are.
func pagination() *rapid.Generator[filtering.Pagination] {
	return rapid.Custom(func(t *rapid.T) filtering.Pagination {
		p := filtering.Pagination{
			Cursor:          rapid.String().Draw(t, "cursor"),
			PreviousCursor:  rapid.String().Draw(t, "previousCursor"),
			FilteredCount:   rapid.Uint64().Draw(t, "filteredCount"),
			TotalCount:      rapid.Uint64().Draw(t, "totalCount"),
			MaxResponseSize: rapid.Uint16().Draw(t, "maxResponseSize"),
			CountsKnown:     rapid.Bool().Draw(t, "countsKnown"),
		}

		if rapid.Bool().Draw(t, "hasAppliedFilter") {
			p.AppliedQueryFilter = gen.QueryFilter().Draw(t, "appliedFilter")
		}

		return p
	})
}

// TestProperty_Pagination_ProtoRoundTrip checks that a page's description comes
// back as itself. The page sizes clamp, as they do on every read of one, and
// the applied filter is otherwise untouched: it is a report, and normalizing it
// would describe a page that was never served.
func TestProperty_Pagination_ProtoRoundTrip(T *testing.T) {
	T.Parallel()

	rapid.Check(T, func(t *rapid.T) {
		sent := pagination().Draw(t, "pagination")

		want := sent
		want.MaxResponseSize = min(want.MaxResponseSize, filtering.MaxQueryFilterLimit)

		if sent.AppliedQueryFilter != nil {
			applied := *sent.AppliedQueryFilter
			if applied.MaxResponseSize != nil {
				applied.MaxResponseSize = new(min(*applied.MaxResponseSize, filtering.MaxQueryFilterLimit))
			}

			want.AppliedQueryFilter = &applied
		}

		var message filteringpb.Pagination
		overTheWire(t, PaginationToProto(sent), &message)

		got, err := PaginationFromProto(&message)
		must.NoError(t, err)
		test.Eq(t, want, got)
	})
}
