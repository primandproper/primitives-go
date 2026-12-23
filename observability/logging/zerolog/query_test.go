package zerolog

import (
	"bytes"
	"encoding/json"
	"net/http"
	"net/url"
	"testing"

	"github.com/primandproper/primitives-go/v3/observability/keys"
	"github.com/primandproper/primitives-go/v3/observability/logging"

	"github.com/shoenig/test"
	"github.com/shoenig/test/must"
)

func TestLogger_WithRequest_query(T *testing.T) {
	T.Parallel()

	callback := func(t *testing.T) *http.Request {
		t.Helper()

		u, err := url.ParseRequestURI("https://example.com/cb?code=SECRET&state=xyz")
		must.NoError(t, err)

		return &http.Request{Method: http.MethodGet, URL: u}
	}

	assertKeysNotValues := func(t *testing.T, line []byte) {
		t.Helper()

		test.StrNotContains(t, string(line), "SECRET")
		test.StrNotContains(t, string(line), "xyz")

		var record map[string]any
		must.NoError(t, json.Unmarshal(line, &record))
		test.Eq(t, any([]any{"code", "state"}), record[keys.URLQueryKeysKey])
	}

	T.Run("records the parameter names and none of the values", func(t *testing.T) {
		t.Parallel()

		var buf bytes.Buffer
		NewZerologLogger(logging.InfoLevel, WithWriter(&buf)).WithRequest(callback(t)).Info("callback")

		assertKeysNotValues(t, buf.Bytes())
	})

	T.Run("and through the response's request", func(t *testing.T) {
		t.Parallel()

		var buf bytes.Buffer
		res := &http.Response{StatusCode: http.StatusFound, Request: callback(t)}
		NewZerologLogger(logging.InfoLevel, WithWriter(&buf)).WithResponse(res).Info("callback")

		assertKeysNotValues(t, buf.Bytes())
	})

	T.Run("a request with no query records no keys", func(t *testing.T) {
		t.Parallel()

		var buf bytes.Buffer
		NewZerologLogger(logging.InfoLevel, WithWriter(&buf)).
			WithRequest(&http.Request{Method: http.MethodGet, URL: &url.URL{Path: "/cb"}}).
			Info("callback")

		test.StrNotContains(t, buf.String(), keys.URLQueryKeysKey)
	})
}
