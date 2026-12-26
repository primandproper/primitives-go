package elasticsearch

import (
	"net/http"
	"net/http/httptest"
	"strings"
	"testing"

	cbnoop "github.com/primandproper/primitives-go/v3/circuitbreaking/noop"
	"github.com/primandproper/primitives-go/v3/observability/keys"
	searchfilter "github.com/primandproper/primitives-go/v3/search/filter"
	"github.com/primandproper/primitives-go/v3/search/internal/telemetrytest"
	textsearch "github.com/primandproper/primitives-go/v3/search/text"

	"github.com/shoenig/test"
	"github.com/shoenig/test/must"
)

// respondingServer answers a request for a field mapping as an empty index does, and
// every other one with status and body.
func respondingServer(t *testing.T, status int, body string) *httptest.Server {
	t.Helper()

	server := httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		w.Header().Set("Content-Type", "application/json")
		w.Header().Set("X-Elastic-Product", "Elasticsearch")
		if strings.Contains(r.URL.Path, "/_mapping/") {
			_, _ = w.Write([]byte(`{}`))
			return
		}
		w.WriteHeader(status)
		_, _ = w.Write([]byte(body))
	}))
	t.Cleanup(server.Close)

	return server
}

func TestIndexManager_Search_KeepsTheQueryOutOfTelemetry(T *testing.T) {
	T.Parallel()

	for _, tc := range []struct {
		name, body string
		status     int
		wantErr    bool
	}{
		{name: "when it succeeds", status: http.StatusOK, body: `{"hits":{"total":{"value":0},"hits":[]}}`},
		{
			name: "when elasticsearch rejects it", status: http.StatusBadRequest, wantErr: true,
			body: `{"error":{"type":"query_shard_exception","reason":"failed to parse [alice@example.com]"}}`,
		},
	} {
		T.Run(tc.name, func(t *testing.T) {
			t.Parallel()

			im, _ := buildTestIndexManagerWithServer(t, respondingServer(t, tc.status, tc.body), cbnoop.NewCircuitBreaker())
			capture := telemetrytest.New(t)
			im.o11y = capture.Observer

			_, err := im.Search(t.Context(), textsearch.SearchRequest{
				Query:  telemetrytest.Email,
				Filter: searchfilter.Eq("owner", telemetrytest.Email),
			})
			test.EqOp(t, tc.wantErr, err != nil)

			test.StrContains(t, capture.Spans(), keys.SearchQueryLengthKey)
			test.StrNotContains(t, capture.Spans(), "alice")
			test.StrNotContains(t, capture.Logs(), "alice")
			if tc.wantErr {
				test.StrContains(t, capture.Logs(), "query_shard_exception")
			}
		})
	}
}

func TestIndexManager_BoundsElasticsearchsErrorText(t *testing.T) {
	t.Parallel()

	huge := strings.Repeat("x", 1<<20)
	server := respondingServer(t, http.StatusBadRequest, `{"error":{"type":"`+huge+`","reason":"`+huge+`"}}`)
	im, _ := buildTestIndexManagerWithServer(t, server, cbnoop.NewCircuitBreaker())

	_, searchErr := im.Search(t.Context(), textsearch.SearchRequest{Query: "query"})
	for _, err := range []error{
		searchErr,
		im.Index(t.Context(), "1", example{}),
		im.Delete(t.Context(), "1"),
		im.Wipe(t.Context()),
	} {
		must.Error(t, err)
		test.StrContains(t, err.Error(), "400 Bad Request")
		test.Less(t, 2048, len(err.Error()))
	}
}
