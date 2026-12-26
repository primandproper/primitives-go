package filtering

import (
	"net/http"
	"net/http/httptest"
	"net/url"
	"testing"

	platformerrors "github.com/primandproper/primitives-go/v3/errors"

	"github.com/shoenig/test"
	"github.com/shoenig/test/must"
)

func TestArchivedIf(T *testing.T) {
	T.Parallel()

	test.EqOp(T, ArchivedAllowed, ArchivedIf(true))
	test.EqOp(T, ArchivedDenied, ArchivedIf(false))
	test.True(T, ArchivedAllowed.Allowed())
	test.False(T, ArchivedDenied.Allowed())
	test.EqOp(T, ArchivedDenied, ArchiveDecision{})
}

func TestArchiveDecision_Apply(T *testing.T) {
	T.Parallel()

	testCases := map[string]struct {
		held            *bool
		expected        *bool
		decision        ArchiveDecision
		expectedCleared bool
	}{
		"allowed and absent": {decision: ArchivedAllowed},
		"allowed and true":   {decision: ArchivedAllowed, held: new(true), expected: new(true)},
		"allowed and false":  {decision: ArchivedAllowed, held: new(false), expected: new(false)},
		"denied and absent":  {decision: ArchivedDenied},
		"denied and true":    {decision: ArchivedDenied, held: new(true), expectedCleared: true},
		"denied and false":   {decision: ArchivedDenied, held: new(false)},
	}

	for name, tc := range testCases {
		T.Run(name, func(t *testing.T) {
			t.Parallel()

			qf := &QueryFilter{IncludeArchived: tc.held}

			test.EqOp(t, tc.expectedCleared, tc.decision.Apply(qf))
			test.Eq(t, tc.expected, qf.IncludeArchived)
		})
	}

	T.Run("nil filter", func(t *testing.T) {
		t.Parallel()

		test.False(t, ArchivedDenied.Apply(nil))
	})
}

func TestExtractQueryFilterFromRequest_archiveDecision(T *testing.T) {
	T.Parallel()

	T.Run("denied excludes archived rows and says so", func(t *testing.T) {
		t.Parallel()

		req := httptest.NewRequestWithContext(t.Context(), http.MethodGet, "/things?includeArchived=true", http.NoBody)

		qf, cleared, err := ExtractQueryFilterFromRequest(req, ArchivedDenied)
		must.NoError(t, err)
		test.True(t, cleared)
		test.Eq(t, DefaultQueryFilter(), qf)
		test.False(t, ToSQLArgs(qf).IncludeArchived.Valid)
	})

	T.Run("allowed honors the client", func(t *testing.T) {
		t.Parallel()

		req := httptest.NewRequestWithContext(t.Context(), http.MethodGet, "/things?includeArchived=true", http.NoBody)

		qf, cleared, err := ExtractQueryFilterFromRequest(req, ArchivedAllowed)
		must.NoError(t, err)
		test.False(t, cleared)

		args := ToSQLArgs(qf)
		test.True(t, args.IncludeArchived.Valid)
		test.True(t, args.IncludeArchived.Bool)
	})

	T.Run("an unreadable value is reported but not as cleared", func(t *testing.T) {
		t.Parallel()

		req := httptest.NewRequestWithContext(t.Context(), http.MethodGet, "/things?includeArchived=perhaps", http.NoBody)

		qf, cleared, err := ExtractQueryFilterFromRequest(req, ArchivedDenied)
		test.ErrorIs(t, err, platformerrors.ErrUnrecognizedInputValue)
		test.False(t, cleared)
		test.Nil(t, qf.IncludeArchived)
	})

	T.Run("another unreadable parameter does not skip the decision", func(t *testing.T) {
		t.Parallel()

		req := httptest.NewRequestWithContext(t.Context(), http.MethodGet, "/things?includeArchived=true&limit=fifty", http.NoBody)

		qf, cleared, err := ExtractQueryFilterFromRequest(req, ArchivedDenied)
		test.ErrorIs(t, err, platformerrors.ErrUnrecognizedInputValue)
		test.True(t, cleared)
		test.Nil(t, qf.IncludeArchived)
	})
}

// FromParams writes onto a filter that may already hold a value. A denial
// covers that value too, but only what the client sent is reported.
func TestQueryFilter_FromParams_archiveDecisionOverHeldValue(T *testing.T) {
	T.Parallel()

	T.Run("denied clears it without blaming the client", func(t *testing.T) {
		t.Parallel()

		qf := &QueryFilter{IncludeArchived: new(true)}

		cleared, err := qf.FromParams(url.Values{}, ArchivedDenied)
		must.NoError(t, err)
		test.False(t, cleared)
		test.Nil(t, qf.IncludeArchived)
	})

	T.Run("allowed keeps it", func(t *testing.T) {
		t.Parallel()

		qf := &QueryFilter{IncludeArchived: new(true)}

		cleared, err := qf.FromParams(url.Values{}, ArchivedAllowed)
		must.NoError(t, err)
		test.False(t, cleared)
		test.Eq(t, new(true), qf.IncludeArchived)
	})
}
