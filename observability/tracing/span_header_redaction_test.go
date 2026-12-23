package tracing

import (
	"bufio"
	"fmt"
	"net/http"
	"strings"
	"testing"

	"github.com/primandproper/primitives-go/v3/observability/keys"

	"github.com/shoenig/test"
	"github.com/shoenig/test/must"
	sdktrace "go.opentelemetry.io/otel/sdk/trace"
)

// recordedAttributes returns the attributes of an ended SDK span as strings,
// keyed by name.
func recordedAttributes(t *testing.T, ros sdktrace.ReadOnlySpan) map[string]string {
	t.Helper()

	attrs := map[string]string{}
	spanAttrs := ros.Attributes()
	for i := range spanAttrs {
		attrs[string(spanAttrs[i].Key)] = spanAttrs[i].Value.String()
	}

	return attrs
}

// assertNoneContain fails if any attribute value contains any of the secrets.
func assertNoneContain(t *testing.T, attrs map[string]string, secrets ...string) {
	t.Helper()

	for _, secret := range secrets {
		for k, v := range attrs {
			if strings.Contains(v, secret) {
				t.Fatalf("secret %q leaked into span attribute %q: %q", secret, k, v)
			}
		}
	}
}

func headerKey(prefix, name string) string {
	return fmt.Sprintf("%s.%s", prefix, http.CanonicalHeaderKey(name))
}

func TestAttachRequestToSpan_redactsHeaders(T *testing.T) {
	T.Parallel()

	T.Run("only allowlisted request headers keep their values", func(t *testing.T) {
		t.Parallel()

		tp := sdktrace.NewTracerProvider(sdktrace.WithSampler(sdktrace.AlwaysSample()))
		_, span := tp.Tracer("test").Start(t.Context(), "test")

		req, err := http.NewRequestWithContext(t.Context(), http.MethodGet, "https://example.com/x", http.NoBody)
		must.NoError(t, err)
		req.Header.Set("Authorization", "Bearer super-secret-token")
		req.Header.Set("Cookie", "session=super-secret-cookie")
		req.Header.Set("X-Api-Key", "super-secret-key")
		req.Header.Set("X-Vendor-Signature", "super-secret-signature")
		req.Header.Set("Content-Type", "application/json")
		req.Header.Set("Accept", "application/cbor")

		AttachRequestToSpan(span, req)
		span.End()

		ros, ok := span.(sdktrace.ReadOnlySpan)
		must.True(t, ok)
		attrs := recordedAttributes(t, ros)

		// A header nobody listed is recorded as present, and only as present:
		// the denylist this replaced would have shipped X-Vendor-Signature.
		for _, name := range []string{"Authorization", "Cookie", "X-Api-Key", "X-Vendor-Signature"} {
			test.EqOp(t, redactedHeaderValue, attrs[headerKey(keys.RequestHeadersKey, name)])
		}

		test.StrContains(t, attrs[headerKey(keys.RequestHeadersKey, "Content-Type")], "application/json")
		test.StrContains(t, attrs[headerKey(keys.RequestHeadersKey, "Accept")], "application/cbor")

		assertNoneContain(t, attrs, "super-secret-token", "super-secret-cookie", "super-secret-key", "super-secret-signature")
	})
}

func TestAttachRequestToSpan_url(T *testing.T) {
	T.Parallel()

	T.Run("records scheme, host and path, and neither the userinfo nor the query", func(t *testing.T) {
		t.Parallel()

		tp := sdktrace.NewTracerProvider(sdktrace.WithSampler(sdktrace.AlwaysSample()))
		_, span := tp.Tracer("test").Start(t.Context(), "test")

		req, err := http.NewRequestWithContext(t.Context(), http.MethodGet, "https://user:pw@host/p?token=SECRET", http.NoBody)
		must.NoError(t, err)
		req.Header.Set("X-Api-Key", "header-value")

		AttachRequestToSpan(span, req)
		span.End()

		ros, ok := span.(sdktrace.ReadOnlySpan)
		must.True(t, ok)
		attrs := recordedAttributes(t, ros)

		test.EqOp(t, "https://host/p", attrs[keys.RequestURIKey])
		assertNoneContain(t, attrs, "pw", "SECRET", "header-value")
	})

	T.Run("a server request's URL is its path", func(t *testing.T) {
		t.Parallel()

		tp := sdktrace.NewTracerProvider(sdktrace.WithSampler(sdktrace.AlwaysSample()))
		_, span := tp.Tracer("test").Start(t.Context(), "test")

		req, err := http.ReadRequest(bufio.NewReader(strings.NewReader("GET /auth/callback?code=SECRET&state=xyz HTTP/1.1\r\nHost: example.com\r\n\r\n")))
		must.NoError(t, err)

		AttachRequestToSpan(span, req)
		span.End()

		ros, ok := span.(sdktrace.ReadOnlySpan)
		must.True(t, ok)
		attrs := recordedAttributes(t, ros)

		test.EqOp(t, "/auth/callback", attrs[keys.RequestURIKey])
		assertNoneContain(t, attrs, "SECRET", "xyz")
	})

	T.Run("a request without a URL records none", func(t *testing.T) {
		t.Parallel()

		tp := sdktrace.NewTracerProvider(sdktrace.WithSampler(sdktrace.AlwaysSample()))
		_, span := tp.Tracer("test").Start(t.Context(), "test")

		AttachRequestToSpan(span, &http.Request{Method: http.MethodGet, Header: http.Header{}})
		span.End()

		ros, ok := span.(sdktrace.ReadOnlySpan)
		must.True(t, ok)

		_, recorded := recordedAttributes(t, ros)[keys.RequestURIKey]
		test.False(t, recorded)
	})
}

func TestAttachResponseToSpan_redactsHeaders(T *testing.T) {
	T.Parallel()

	T.Run("only allowlisted response headers keep their values", func(t *testing.T) {
		t.Parallel()

		tp := sdktrace.NewTracerProvider(sdktrace.WithSampler(sdktrace.AlwaysSample()))
		_, span := tp.Tracer("test").Start(t.Context(), "test")

		res := &http.Response{
			StatusCode: http.StatusOK,
			Header:     http.Header{},
		}
		res.Header.Set("Set-Cookie", "session=super-secret-cookie")
		res.Header.Set("Location", "https://example.com/next?token=super-secret-token")
		res.Header.Set("Content-Type", "text/plain")

		AttachResponseToSpan(span, res)
		span.End()

		ros, ok := span.(sdktrace.ReadOnlySpan)
		must.True(t, ok)
		attrs := recordedAttributes(t, ros)

		test.EqOp(t, redactedHeaderValue, attrs[headerKey(keys.ResponseHeadersKey, "Set-Cookie")])
		test.EqOp(t, redactedHeaderValue, attrs[headerKey(keys.ResponseHeadersKey, "Location")])
		test.StrContains(t, attrs[headerKey(keys.ResponseHeadersKey, "Content-Type")], "text/plain")

		assertNoneContain(t, attrs, "super-secret-cookie", "super-secret-token")
	})
}
