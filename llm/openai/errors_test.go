package openai

import (
	"context"
	"errors"
	"net/http"
	"testing"
	"time"

	"github.com/primandproper/primitives-go/v3/llm"

	"github.com/shoenig/test"
	"github.com/shoenig/test/must"
)

func TestNormalizeError(T *testing.T) {
	T.Parallel()

	T.Run("maps every refusal the API documents", func(t *testing.T) {
		t.Parallel()

		sentinels := []error{
			llm.ErrRateLimited, llm.ErrContextTooLong, llm.ErrAuthentication, llm.ErrModelNotFound,
			llm.ErrContentFiltered, llm.ErrInvalidRequest, llm.ErrUnsupportedFeature,
		}

		for _, tc := range []struct {
			want   error
			name   string
			body   string
			status int
		}{
			{name: "credentials", status: 401, want: llm.ErrAuthentication, body: `{"error":{"code":"invalid_api_key"}}`},
			{name: "permission", status: 403, want: llm.ErrAuthentication, body: `{"error":{"code":null}}`},
			{name: "model", status: 404, want: llm.ErrModelNotFound, body: `{"error":{"code":"model_not_found"}}`},
			{name: "a model the project cannot reach", status: 403, want: llm.ErrModelNotFound, body: `{"error":{"code":"model_not_found"}}`},
			{name: "too large", status: 413, want: llm.ErrInvalidRequest, body: `{"error":{}}`},
			{name: "unprocessable", status: 422, want: llm.ErrInvalidRequest, body: `{"error":{}}`},
			{name: "rate", status: 429, want: llm.ErrRateLimited, body: `{"error":{"code":"rate_limit_exceeded"}}`},
			{name: "quota", status: 429, want: llm.ErrRateLimited, body: `{"error":{"code":"insufficient_quota"}}`},
			{name: "context", status: 400, want: llm.ErrContextTooLong, body: `{"error":{"code":"context_length_exceeded"}}`},
			{name: "filter", status: 400, want: llm.ErrContentFiltered, body: `{"error":{"code":"content_filter"}}`},
			{name: "policy", status: 400, want: llm.ErrContentFiltered, body: `{"error":{"code":"content_policy_violation"}}`},
			{name: "malformed", status: 400, want: llm.ErrInvalidRequest, body: `{"error":{"code":"invalid_value"}}`},
			{name: "a numeric code", status: 400, want: llm.ErrInvalidRequest, body: `{"error":{"code":400}}`},
			{name: "an error that is a string", status: 404, want: llm.ErrModelNotFound, body: `{"error":"no such model"}`},
			{name: "a proxy's page", status: 401, want: llm.ErrAuthentication, body: `<html>no</html>`},
			{name: "overloaded", status: 503, body: `{"error":{"type":"server_error"}}`},
		} {
			server := newStubServer(t, replyJSON(tc.status, tc.body))
			provider, _ := server.provider(t)

			_, err := provider.Completion(t.Context(), helloRequest())
			must.Error(t, err)

			for _, sentinel := range sentinels {
				test.EqOp(t, sentinel == tc.want, errors.Is(err, sentinel), test.Sprintf("%s: %v", tc.name, sentinel)) //nolint:errorlint // Identity is the question.
			}
		}
	})

	T.Run("maps an error event by its code, then its type", func(t *testing.T) {
		t.Parallel()

		for body, want := range map[string]error{
			`{"code":"context_length_exceeded","type":"invalid_request_error"}`: llm.ErrContextTooLong,
			`{"code":null,"type":"invalid_request_error"}`:                      llm.ErrInvalidRequest,
			`{"type":"authentication_error"}`:                                   llm.ErrAuthentication,
			`{"type":"permission_error"}`:                                       llm.ErrAuthentication,
			`{"type":"not_found_error"}`:                                        llm.ErrModelNotFound,
			`{"code":"unheard_of","type":"tokens"}`:                             llm.ErrRateLimited,
			`{"code":429}`:                                                      llm.ErrRateLimited,
		} {
			test.ErrorIs(t, normalizeError(errors.New("received error while streaming: "+body)), want)
		}
	})

	T.Run("leaves anything else alone", func(t *testing.T) {
		t.Parallel()

		test.NoError(t, normalizeError(nil))

		for _, err := range []error{
			context.Canceled,
			errors.New("received error while streaming: not json"),
			errors.New(`received error while streaming: {"type":"server_error"}`),
		} {
			test.True(t, normalizeError(err) == err) //nolint:errorlint // Unchanged means identical.
		}
	})
}

func TestParseRetryAfter(T *testing.T) {
	T.Parallel()

	T.Run("standard", func(t *testing.T) {
		t.Parallel()

		now := time.Date(2026, time.January, 2, 3, 4, 5, 0, time.UTC)

		for value, want := range map[string]time.Duration{
			"12": 12 * time.Second,
			now.Add(time.Minute).Format(http.TimeFormat):  time.Minute,
			now.Add(-time.Minute).Format(http.TimeFormat): 0,
			"-3":   0,
			"soon": 0,
			"":     0,
		} {
			header := http.Header{}
			header.Set("Retry-After", value)
			test.EqOp(t, want, parseRetryAfter(header, now), test.Sprintf("%q", value))
		}
	})
}
