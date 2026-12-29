package algolia

import (
	"fmt"
	"net/http"
	"strings"
	"testing"

	cbnoop "github.com/primandproper/primitives-go/v3/circuitbreaking/noop"
	platformerrors "github.com/primandproper/primitives-go/v3/errors"
	"github.com/primandproper/primitives-go/v3/observability/keys"
	searchfilter "github.com/primandproper/primitives-go/v3/search/filter"
	"github.com/primandproper/primitives-go/v3/search/internal/telemetrytest"
	textsearch "github.com/primandproper/primitives-go/v3/search/text"

	"github.com/algolia/algoliasearch-client-go/v3/algolia/errs"
	"github.com/shoenig/test"
	"github.com/shoenig/test/must"
)

func TestIndexManager_Search_KeepsTheQueryOutOfTelemetry(T *testing.T) {
	T.Parallel()

	const echo = `"query":"alice@example.com","params":"query=alice%40example.com"`

	for _, tc := range []struct {
		name, body string
		status     int
		wantErr    bool
	}{
		{name: "when it succeeds", status: http.StatusOK, body: `{"hits":[{"objectID":"1"}],"nbHits":1,"nbPages":1,` + echo + `}`},
		{name: "when algolia rejects it", status: http.StatusBadRequest, body: `{"message":"cannot search alice@example.com","status":400}`, wantErr: true},
		// The SDK quotes a body it cannot decode, and a response repeats the query.
		{name: "when the response will not decode", status: http.StatusOK, body: `{` + echo, wantErr: true},
	} {
		T.Run(tc.name, func(t *testing.T) {
			t.Parallel()

			im, _ := buildTestIndexManagerWithMockServer(t, http.HandlerFunc(func(w http.ResponseWriter, _ *http.Request) {
				w.WriteHeader(tc.status)
				_, _ = w.Write([]byte(tc.body))
			}), cbnoop.NewCircuitBreaker())
			capture := telemetrytest.New(t)
			im.o11y = capture.Observer

			_, err := im.Search(t.Context(), textsearch.SearchRequest{
				Query:  telemetrytest.Email,
				Filter: searchfilter.Eq("owner", telemetrytest.Email),
			})
			test.EqOp(t, tc.wantErr, err != nil)
			// Some loggers print an error's whole chain.
			test.StrNotContains(t, fmt.Sprintf("%+v", err), "alice")

			for _, output := range []string{capture.Logs(), capture.Spans()} {
				test.StrContains(t, output, keys.SearchQueryLengthKey)
				test.StrNotContains(t, output, "alice")
			}
		})
	}
}

func TestIndexManager_BoundsAlgoliasErrorText(T *testing.T) {
	T.Parallel()

	huge := strings.Repeat("x", 1<<20)

	for name, body := range map[string]string{
		"a message":            `{"message":"` + huge + `","status":400}`,
		"a body not from them": huge,
	} {
		T.Run(name, func(t *testing.T) {
			t.Parallel()

			im, _ := buildTestIndexManagerWithMockServer(t, http.HandlerFunc(func(w http.ResponseWriter, _ *http.Request) {
				w.WriteHeader(http.StatusBadRequest)
				_, _ = w.Write([]byte(body))
			}), cbnoop.NewCircuitBreaker())

			_, searchErr := im.Search(t.Context(), textsearch.SearchRequest{Query: "query"})
			for _, err := range []error{
				searchErr,
				im.Index(t.Context(), "1", example{}),
				im.Delete(t.Context(), "1"),
				im.Wipe(t.Context()),
			} {
				must.Error(t, err)
				test.Less(t, 1024, len(err.Error()))
			}
		})
	}
}

func Test_quoteSDKError(T *testing.T) {
	T.Parallel()

	T.Run("leaves alone an error with nothing to change", func(t *testing.T) {
		t.Parallel()

		test.NoError(t, quoteSDKError(nil))
		test.EqOp(t, errs.ErrMissingObjectID, quoteSDKError(errs.ErrMissingObjectID))
	})

	T.Run("still answers for the error it replaced", func(t *testing.T) {
		t.Parallel()

		original := &errs.AlgoliaErr{Message: "no " + telemetrytest.Email, Status: http.StatusBadRequest}
		err := quoteSDKError(original, telemetrytest.Email)
		test.EqOp(t, "Algolia API error [400] no [redacted]", err.Error())
		test.ErrorIs(t, err, error(original))

		var got *errs.AlgoliaErr
		must.True(t, platformerrors.As(err, &got))
		test.EqOp(t, original, got)
	})
}
