package httpclient

import (
	"net/http"

	"github.com/primandproper/primitives-go/v3/observability/logging"

	semconv "go.opentelemetry.io/otel/semconv/v1.41.0"
	"go.opentelemetry.io/otel/trace"
)

// spanURLTransport cuts the url.full attribute on otelhttp's client span down to
// scheme, host and path.
//
// otelhttp strips userinfo from the URL it records and keeps the query, which is
// where a signed URL's signature, a vendor's API key or an OAuth code travels,
// and it has no option to do otherwise. So this sits directly inside
// otelhttp.NewTransport, where the span in the request's context is otelhttp's
// and its attributes are already set: setting url.full again replaces the value,
// and only the redacted one is exported.
//
// It must not be installed anywhere else, since the span it would find there is
// the caller's.
type spanURLTransport struct {
	base http.RoundTripper
}

var _ http.RoundTripper = (*spanURLTransport)(nil)

// RoundTrip redacts the span's URL, then sends the request as it was given.
func (t *spanURLTransport) RoundTrip(req *http.Request) (*http.Response, error) {
	if span := trace.SpanFromContext(req.Context()); span.IsRecording() {
		span.SetAttributes(semconv.URLFull(logging.RedactedURL(req.URL)))
	}

	return t.base.RoundTrip(req)
}
