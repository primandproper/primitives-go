package slog

import (
	"bytes"
	"net/http"
	"net/url"
	"strings"
	"testing"

	"github.com/primandproper/primitives-go/v3/observability/logging"

	"github.com/shoenig/test"
	"pgregory.net/rapid"
)

// querySecret marks every generated query value, so the property can ask
// whether any value reached the output, raw or escaped, without mistaking a
// one-character value for a substring of the timestamp.
const querySecret = "qsecret"

func TestProperty_Logger_WithRequest_NoQueryValues(T *testing.T) {
	T.Parallel()

	name := rapid.String().Filter(func(s string) bool { return !strings.Contains(s, querySecret) })
	value := rapid.Custom(func(rt *rapid.T) string { return querySecret + rapid.String().Draw(rt, "value") })

	rapid.Check(T, func(rt *rapid.T) {
		query := url.Values(rapid.MapOf(name, rapid.SliceOfN(value, 1, 4)).Draw(rt, "query"))
		req := &http.Request{Method: http.MethodGet, URL: &url.URL{Path: "/cb", RawQuery: query.Encode()}}

		var buf bytes.Buffer
		logger := NewSlogLogger(logging.DebugLevel, WithWriter(&buf))
		logger.WithRequest(req).Info("request")
		logger.WithResponse(&http.Response{StatusCode: http.StatusOK, Request: req}).Info("response")

		test.StrNotContains(rt, buf.String(), querySecret)
	})
}
