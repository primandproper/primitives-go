package anthropic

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

	anthropicsdk "github.com/anthropics/anthropic-sdk-go"
)

// apiErrorBody is the error envelope Anthropic sends, both as the body of a
// refused request and as the data of a stream's error event.
type apiErrorBody struct {
	Error struct {
		Type    string `json:"type"`
		Message string `json:"message"`
	} `json:"error"`
}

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

	if apiErr, ok := errors.AsType[*anthropicsdk.Error](err); ok {
		var body apiErrorBody
		if jsonErr := json.Unmarshal([]byte(apiErr.RawJSON()), &body); jsonErr != nil {
			// A proxy's error page, say. The status still classifies it.
			body = apiErrorBody{}
		}

		var retryAfter time.Duration
		if apiErr.Response != nil {
			retryAfter = parseRetryAfter(apiErr.Response.Header, time.Now())
		}

		return classify(err, apiErr.StatusCode, body.Error.Message, retryAfter)
	}

	// A failure after the stream has started has no status code, and the SDK
	// reports it as text with the event's JSON on the end.
	if _, data, ok := strings.Cut(err.Error(), "received error while streaming: "); ok {
		var body apiErrorBody
		if jsonErr := json.Unmarshal([]byte(data), &body); jsonErr == nil {
			return classify(err, statusForType(body.Error.Type), body.Error.Message, 0)
		}
	}

	return err
}

// classify picks the sentinel for a status and message and wraps err in it.
//
// The message is only consulted for the two conditions Anthropic reports as a
// plain invalid_request_error.
func classify(err error, status int, message string, retryAfter time.Duration) error {
	var sentinel error

	switch status {
	case http.StatusTooManyRequests:
		sentinel = &llm.RateLimitError{RetryAfter: retryAfter}
	case http.StatusUnauthorized, http.StatusForbidden:
		sentinel = llm.ErrAuthentication
	case http.StatusNotFound:
		sentinel = llm.ErrModelNotFound
	case http.StatusBadRequest, http.StatusRequestEntityTooLarge:
		sentinel = llm.ErrInvalidRequest

		message = strings.ToLower(message)
		switch {
		case strings.Contains(message, "prompt is too long"),
			strings.Contains(message, "context limit"),
			strings.Contains(message, "context window"),
			strings.Contains(message, "context_length"):
			sentinel = llm.ErrContextTooLong
		case strings.Contains(message, "content filtering"):
			sentinel = llm.ErrContentFiltered
		}
	default:
		return err
	}

	return fmt.Errorf("%w: %w", sentinel, err)
}

// statusForType is the status Anthropic documents for an error type, or zero
// for one that llm has no sentinel for.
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
	case "request_too_large":
		return http.StatusRequestEntityTooLarge
	case "rate_limit_error":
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
