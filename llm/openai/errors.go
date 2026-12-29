package openai

import (
	"encoding/json"
	"errors"
	"fmt"
	"net/http"
	"strconv"
	"strings"
	"time"

	platformerrors "github.com/primandproper/primitives-go/v3/errors"
	"github.com/primandproper/primitives-go/v3/llm"

	openaisdk "github.com/openai/openai-go"
)

// normalizeError maps an error from the SDK onto llm's sentinels, keeping the
// original in the chain for its message.
//
// An error with no platform-level meaning — a transport failure, a timeout, an
// overloaded server — is returned unchanged, because inventing one would be a
// lie.
func normalizeError(err error) error {
	if err == nil {
		return nil
	}

	if apiErr, ok := errors.AsType[*openaisdk.Error](err); ok {
		var retryAfter time.Duration
		if apiErr.Response != nil {
			retryAfter = parseRetryAfter(apiErr.Response.Header, time.Now())
		}

		return classify(err, apiErr.StatusCode, apiErr.Code, retryAfter)
	}

	// A failure after the stream has started has no status code, and the SDK
	// reports it as text with the error object's JSON on the end.
	if _, data, ok := strings.Cut(err.Error(), "received error while streaming: "); ok {
		var body struct {
			// Code is a string from OpenAI and a status number from some
			// compatible servers.
			Code any    `json:"code"`
			Type string `json:"type"`
		}

		if jsonErr := json.Unmarshal([]byte(data), &body); jsonErr == nil {
			status := statusForType(body.Type)
			if number, isNumber := body.Code.(float64); isNumber {
				status = int(number)
			}

			code, _ := body.Code.(string) //nolint:errcheck // Anything else is no code at all.

			return classify(err, status, code, 0)
		}
	}

	return err
}

// classify picks the sentinel for an error and wraps err in it. The code is the
// more specific of the two, so it is consulted first.
func classify(err error, status int, code string, retryAfter time.Duration) error {
	sentinel := sentinelForCode(code)
	if sentinel == nil {
		sentinel = sentinelForStatus(status)
	}

	if sentinel == nil {
		return err
	}

	// Rate limits carry data, so they get a type rather than a sentinel.
	if errors.Is(sentinel, llm.ErrRateLimited) {
		sentinel = &llm.RateLimitError{RetryAfter: retryAfter}
	}

	return fmt.Errorf("%w: %w", sentinel, err)
}

func sentinelForCode(code string) error {
	switch code {
	case "context_length_exceeded":
		return llm.ErrContextTooLong
	case "content_filter", "content_policy_violation":
		return llm.ErrContentFiltered
	case "invalid_api_key":
		return llm.ErrAuthentication
	case "model_not_found":
		return llm.ErrModelNotFound
	case "rate_limit_exceeded", "insufficient_quota":
		return llm.ErrRateLimited
	default:
		return nil
	}
}

func sentinelForStatus(status int) error {
	switch status {
	case http.StatusTooManyRequests:
		return llm.ErrRateLimited
	case http.StatusUnauthorized, http.StatusForbidden:
		return llm.ErrAuthentication
	case http.StatusNotFound:
		return llm.ErrModelNotFound
	case http.StatusBadRequest, http.StatusRequestEntityTooLarge, http.StatusUnprocessableEntity:
		return llm.ErrInvalidRequest
	default:
		return nil
	}
}

// statusForType is the status OpenAI sends an error type with, or zero for one
// that llm has no sentinel for.
func statusForType(errorType string) int {
	switch errorType {
	case "invalid_request_error":
		return http.StatusBadRequest
	case "authentication_error":
		return http.StatusUnauthorized
	case "permission_error":
		return http.StatusForbidden
	case "not_found_error":
		return http.StatusNotFound
	case "rate_limit_error", "insufficient_quota", "tokens", "requests":
		return http.StatusTooManyRequests
	default:
		return 0
	}
}

// parseRetryAfter reads a Retry-After header in either of its forms. It returns
// zero, which llm.RateLimitError defines as "no advice", for anything else.
func parseRetryAfter(header http.Header, now time.Time) time.Duration {
	value := strings.TrimSpace(header.Get("Retry-After"))

	if seconds, err := strconv.Atoi(value); err == nil {
		return max(0, time.Duration(seconds)*time.Second)
	}

	if at, err := http.ParseTime(value); err == nil {
		return max(0, at.Sub(now))
	}

	return 0
}

// invalidRequest reports a request this package refuses to send.
func invalidRequest(format string, args ...any) error {
	return platformerrors.Wrap(llm.ErrInvalidRequest, fmt.Sprintf(format, args...))
}
