package httpclient

import (
	"bytes"
	"errors"
	"net/http"
	"net/url"
	"strings"
	"testing"

	"github.com/primandproper/primitives-go/v3/observability/keys"
	"github.com/primandproper/primitives-go/v3/observability/logging"
	slogbackend "github.com/primandproper/primitives-go/v3/observability/logging/slog"

	"github.com/shoenig/test"
	"github.com/shoenig/test/must"
)

// vendorURL is an outbound call carrying its credentials in the query, the way
// a good many vendor APIs and every signed URL do.
const vendorURL = "https://vendor.example/v1/things?api_key=SECRETKEY&sig=SECRETSIG"

// assertNoQueryValues fails if any line the client logged carries a value from
// vendorURL's query, and checks that the lines it was meant to write are there,
// naming the parameters instead.
func assertNoQueryValues(t *testing.T, logged string, wantMessages ...string) {
	t.Helper()

	test.StrNotContains(t, logged, "SECRETKEY")
	test.StrNotContains(t, logged, "SECRETSIG")
	test.StrContains(t, logged, `"`+keys.URLQueryKeysKey+`":["api_key","sig"]`)

	for _, msg := range wantMessages {
		test.StrContains(t, logged, msg)
	}
}

func TestClient_logsNoQueryValues(T *testing.T) {
	T.Parallel()

	// loggingClient builds a client over base whose resilience layers log to buf
	// through a real backend, so the assertion is on the bytes an operator would
	// read rather than on what a stub was handed.
	loggingClient := func(t *testing.T, buf *bytes.Buffer, base http.RoundTripper, opts ...Option) *http.Client {
		t.Helper()

		logger := slogbackend.NewSlogLogger(logging.DebugLevel, slogbackend.WithWriter(buf))

		return newClient(t, append([]Option{WithTransport(base), WithLogger(logger)}, opts...)...)
	}

	T.Run("retrying a 503 and giving up", func(t *testing.T) {
		t.Parallel()

		var buf bytes.Buffer
		client := loggingClient(t, &buf, roundTripperFunc(func(*http.Request) (*http.Response, error) {
			resp := response(http.StatusServiceUnavailable, "down")
			resp.Header.Set("Retry-After", "0")

			return resp, nil
		}), WithRetryPolicy(&immediatePolicy{attempts: 3}))

		resp, err := get(t.Context(), client, vendorURL)
		must.NoError(t, err)
		t.Cleanup(func() { _ = resp.Body.Close() })

		assertNoQueryValues(t, buf.String(), "honoring Retry-After", "giving up on request after retrying")
	})

	T.Run("retrying a transport error and giving up", func(t *testing.T) {
		t.Parallel()

		var buf bytes.Buffer
		client := loggingClient(t, &buf, roundTripperFunc(func(*http.Request) (*http.Response, error) {
			return nil, errors.New("connection reset by peer")
		}), WithRetryPolicy(&immediatePolicy{attempts: 3}))

		resp, err := get(t.Context(), client, vendorURL)
		if resp != nil {
			_ = resp.Body.Close()
		}
		must.Error(t, err)

		assertNoQueryValues(t, buf.String(), "giving up on request after retrying")
	})

	T.Run("succeeding after a retry", func(t *testing.T) {
		t.Parallel()

		var (
			buf   bytes.Buffer
			calls int
		)
		client := loggingClient(t, &buf, roundTripperFunc(func(*http.Request) (*http.Response, error) {
			calls++
			if calls == 1 {
				return response(http.StatusBadGateway, "nope"), nil
			}

			return response(http.StatusOK, "fine"), nil
		}), WithRetryPolicy(&immediatePolicy{attempts: 3}))

		resp, err := get(t.Context(), client, vendorURL)
		must.NoError(t, err)
		t.Cleanup(func() { _ = resp.Body.Close() })

		assertNoQueryValues(t, buf.String(), "request succeeded after retrying")
	})

	T.Run("refusing with the circuit open", func(t *testing.T) {
		t.Parallel()

		var buf bytes.Buffer
		client := loggingClient(t, &buf, roundTripperFunc(func(*http.Request) (*http.Response, error) {
			return response(http.StatusOK, "fine"), nil
		}), WithCircuitBreaker(openBreaker()))

		resp, err := get(t.Context(), client, vendorURL)
		if resp != nil {
			_ = resp.Body.Close()
		}
		must.Error(t, err)

		assertNoQueryValues(t, buf.String(), "refusing request, circuit is open")
	})
}

func TestExchange_errorCarriesNoQueryValues(T *testing.T) {
	T.Parallel()

	T.Run("a transport error's URL keeps scheme, host and path", func(t *testing.T) {
		t.Parallel()

		cause := errors.New("connection reset by peer")
		transport := &recordingTransport{err: cause}

		_, err := Exchange[claim](t.Context(), exchangeClient(t, transport), http.MethodGet, "https://user:pw@vendor.example/v1/things?api_key=SECRETKEY", nil)
		must.Error(t, err)

		test.StrNotContains(t, err.Error(), "SECRETKEY")
		test.StrNotContains(t, err.Error(), "pw")
		test.StrContains(t, err.Error(), "https://vendor.example/v1/things")

		var urlErr *url.Error
		must.True(t, errors.As(err, &urlErr))
		test.EqOp(t, "https://vendor.example/v1/things", urlErr.URL)
		test.ErrorIs(t, err, cause)
	})

	T.Run("a shared *url.Error is not edited", func(t *testing.T) {
		t.Parallel()

		shared := &url.Error{Op: "Get", URL: vendorURL, Err: errors.New("boom")}

		redacted := redactURLError(&http.Request{URL: &url.URL{}}, shared)

		test.EqOp(t, vendorURL, shared.URL)
		test.False(t, strings.Contains(redacted.Error(), "SECRET"))
	})

	T.Run("an error that is not a *url.Error is returned as it is", func(t *testing.T) {
		t.Parallel()

		cause := errors.New("boom")

		test.EqOp(t, cause, redactURLError(&http.Request{}, cause))
	})
}
