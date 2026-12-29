package anthropic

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
			{name: "credentials", status: 401, want: llm.ErrAuthentication, body: `{"error":{"type":"authentication_error"}}`},
			{name: "permission", status: 403, want: llm.ErrAuthentication, body: `{"error":{"type":"permission_error"}}`},
			{name: "model", status: 404, want: llm.ErrModelNotFound, body: `{"error":{"type":"not_found_error"}}`},
			{name: "too large", status: 413, want: llm.ErrInvalidRequest, body: `{"error":{"type":"request_too_large"}}`},
			{name: "rate", status: 429, want: llm.ErrRateLimited, body: `{"error":{"type":"rate_limit_error"}}`},
			{
				name: "context", status: 400, want: llm.ErrContextTooLong,
				body: `{"error":{"type":"invalid_request_error","message":"input length and max_tokens exceed context limit"}}`,
			},
			{
				name: "filter", status: 400, want: llm.ErrContentFiltered,
				body: `{"error":{"type":"invalid_request_error","message":"Output blocked by content filtering policy"}}`,
			},
			{
				// Naming a token parameter does not make it a context overflow.
				name: "malformed", status: 400, want: llm.ErrInvalidRequest,
				body: `{"error":{"type":"invalid_request_error","message":"max_tokens: must be positive"}}`,
			},
			{name: "a proxy's page", status: 401, want: llm.ErrAuthentication, body: `<html>no</html>`},
			{name: "overloaded", status: 529, body: `{"error":{"type":"overloaded_error"}}`},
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

	T.Run("maps an error event by its type", func(t *testing.T) {
		t.Parallel()

		for errorType, want := range map[string]error{
			"invalid_request_error": llm.ErrInvalidRequest,
			"authentication_error":  llm.ErrAuthentication,
			"permission_error":      llm.ErrAuthentication,
			"not_found_error":       llm.ErrModelNotFound,
			"request_too_large":     llm.ErrInvalidRequest,
			"rate_limit_error":      llm.ErrRateLimited,
		} {
			err := normalizeError(errors.New(`received error while streaming: {"error":{"type":"` + errorType + `"}}`))
			test.ErrorIs(t, err, want)
		}
	})

	T.Run("leaves anything else alone", func(t *testing.T) {
		t.Parallel()

		test.NoError(t, normalizeError(nil))

		for _, err := range []error{
			context.Canceled,
			errors.New("received error while streaming: not json"),
			errors.New(`received error while streaming: {"error":{"type":"overloaded_error"}}`),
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
