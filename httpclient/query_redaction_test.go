package httpclient

import (
	"bytes"
	"errors"
	"fmt"
	"net"
	"net/http"
	"net/url"
	"strings"
	"testing"

	platformerrors "github.com/primandproper/primitives-go/v3/errors"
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
}

// errVendorDown is the sentinel a caller's own wrapper carries, standing in for
// the kind of classification a custom Doer or RoundTripper adds above the
// *url.Error the standard client produces.
var errVendorDown = errors.New("vendor down")

// vendorError is a wrapper of a type this package has never heard of, so the
// redaction cannot rebuild it and has to preserve it as it is.
type vendorError struct {
	err error
}

func (e *vendorError) Error() string        { return "vendor call failed: " + e.err.Error() }
func (e *vendorError) Unwrap() error        { return e.err }
func (e *vendorError) Is(target error) bool { return target == errVendorDown }

func TestRedactURLError(T *testing.T) {
	T.Parallel()

	const redactedVendorURL = "https://vendor.example/v1/things"

	// failure is what http.Client.Do hands back for vendorURL with userinfo in
	// it: a *url.Error whose URL has the password starred out and the query
	// intact.
	failure := func() (*url.Error, error) {
		cause := errors.New("connection reset by peer")

		return &url.Error{Op: "Get", URL: "https://user:***@" + strings.TrimPrefix(vendorURL, "https://"), Err: cause}, cause
	}

	assertRedacted := func(t *testing.T, err error) {
		t.Helper()

		for _, rendered := range []string{err.Error(), fmt.Sprintf("%v", err), fmt.Sprintf("%+v", err)} {
			test.StrNotContains(t, rendered, "SECRET")
			test.StrNotContains(t, rendered, "user:")
		}

		var urlErr *url.Error
		must.True(t, errors.As(err, &urlErr))
		test.StrNotContains(t, urlErr.URL, "SECRET")
		test.StrNotContains(t, urlErr.URL, "user:")
	}

	T.Run("a plain *url.Error", func(t *testing.T) {
		t.Parallel()

		urlErr, cause := failure()
		redacted := redactURLError(&http.Request{}, urlErr)

		assertRedacted(t, redacted)
		test.EqOp(t, `Get "`+redactedVendorURL+`": connection reset by peer`, redacted.Error())
		test.ErrorIs(t, redacted, cause)

		var got *url.Error
		must.True(t, errors.As(redacted, &got))
		test.EqOp(t, redactedVendorURL, got.URL)
		test.EqOp(t, "Get", got.Op)
	})

	T.Run("a wrapper carrying a sentinel keeps it", func(t *testing.T) {
		t.Parallel()

		urlErr, cause := failure()
		redacted := redactURLError(&http.Request{}, &vendorError{err: urlErr})

		assertRedacted(t, redacted)
		test.EqOp(t, `vendor call failed: Get "`+redactedVendorURL+`": connection reset by peer`, redacted.Error())
		test.ErrorIs(t, redacted, errVendorDown)
		test.ErrorIs(t, redacted, cause)

		var wrapper *vendorError
		test.True(t, errors.As(redacted, &wrapper))
	})

	T.Run("a wrapper that already formatted the URL into its message", func(t *testing.T) {
		t.Parallel()

		urlErr, cause := failure()
		wrapped := fmt.Errorf("calling %s: %w: %w", urlErr.URL, errVendorDown, urlErr)

		redacted := redactURLError(&http.Request{}, wrapped)

		assertRedacted(t, redacted)
		test.EqOp(t, `calling `+redactedVendorURL+`: vendor down: Get "`+redactedVendorURL+`": connection reset by peer`, redacted.Error())
		test.ErrorIs(t, redacted, errVendorDown)
		test.ErrorIs(t, redacted, cause)
	})

	T.Run("through this module's Wrap, in every verb", func(t *testing.T) {
		t.Parallel()

		urlErr, cause := failure()
		redacted := platformerrors.Wrap(redactURLError(&http.Request{}, &vendorError{err: urlErr}), "sending the request")

		assertRedacted(t, redacted)
		test.ErrorIs(t, redacted, errVendorDown)
		test.ErrorIs(t, redacted, cause)
	})

	T.Run("every *url.Error in a joined error", func(t *testing.T) {
		t.Parallel()

		first, _ := failure()
		second := &url.Error{Op: "Post", URL: "https://other.example/hook?token=SECRETTOKEN", Err: errors.New("refused")}

		redacted := redactURLError(&http.Request{}, errors.Join(first, second))

		assertRedacted(t, redacted)
		test.StrContains(t, redacted.Error(), `Post "https://other.example/hook": refused`)
	})

	T.Run("net.Error resolves to the redacted copy", func(t *testing.T) {
		t.Parallel()

		urlErr, _ := failure()

		var netErr net.Error
		must.True(t, errors.As(redactURLError(&http.Request{}, &vendorError{err: urlErr}), &netErr))
		test.StrNotContains(t, netErr.Error(), "SECRET")
	})

	T.Run("a shared *url.Error is not edited", func(t *testing.T) {
		t.Parallel()

		shared, _ := failure()
		original := shared.URL

		redacted := redactURLError(&http.Request{}, &vendorError{err: shared})

		test.EqOp(t, original, shared.URL)
		test.StrNotContains(t, redacted.Error(), "SECRET")
	})

	T.Run("an unparseable URL falls back to the request's", func(t *testing.T) {
		t.Parallel()

		request, err := http.NewRequestWithContext(t.Context(), http.MethodGet, vendorURL, http.NoBody)
		must.NoError(t, err)

		redacted := redactURLError(request, &url.Error{Op: "Get", URL: "%zz?api_key=SECRETKEY", Err: errors.New("boom")})

		test.StrNotContains(t, redacted.Error(), "SECRET")
		test.StrContains(t, redacted.Error(), redactedVendorURL)
	})

	T.Run("a URL with nothing to redact is returned as it is", func(t *testing.T) {
		t.Parallel()

		wrapped := &vendorError{err: &url.Error{Op: "Get", URL: redactedVendorURL, Err: errors.New("boom")}}

		test.EqOp(t, error(wrapped), redactURLError(&http.Request{}, wrapped))
	})

	T.Run("an error that is not a *url.Error is returned as it is", func(t *testing.T) {
		t.Parallel()

		cause := errors.New("boom")

		test.EqOp(t, cause, redactURLError(&http.Request{}, cause))
	})
}
