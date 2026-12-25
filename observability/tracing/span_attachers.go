package tracing

import (
	"fmt"
	"net/http"
	"time"

	"github.com/primandproper/primitives-go/v3/observability/keys"
	"github.com/primandproper/primitives-go/v3/observability/logging"

	"github.com/mssola/useragent"
	"go.opentelemetry.io/otel/attribute"
	"go.opentelemetry.io/otel/codes"
	"go.opentelemetry.io/otel/trace"
)

func keyValueForValue(k string, x any) attribute.KeyValue {
	if x == nil {
		return attribute.String(k, "nil")
	}

	switch v := x.(type) {
	case bool:
		return attribute.Bool(k, v)
	case []bool:
		return attribute.BoolSlice(k, v)
	case int:
		return attribute.Int(k, v)
	case []int:
		return attribute.IntSlice(k, v)
	case uint8:
		return attribute.Int64(k, int64(v))
	case uint16:
		return attribute.Int64(k, int64(v))
	case uint32:
		return attribute.Int64(k, int64(v))
	case uint64:
		return attribute.String(k, fmt.Sprintf("%d", v))
	case int64:
		return attribute.Int64(k, v)
	case []int64:
		return attribute.Int64Slice(k, v)
	case float64:
		return attribute.Float64(k, v)
	case []float64:
		return attribute.Float64Slice(k, v)
	case string:
		return attribute.String(k, v)
	case []string:
		return attribute.StringSlice(k, v)
	case time.Time:
		return attribute.String(k, v.Format(time.RFC3339Nano))
	case fmt.Stringer:
		return attribute.Stringer(k, v)
	default:
		return attribute.String(k, fmt.Sprintf("%+v", x))
	}
}

func AttachToSpan[T any](span trace.Span, attachmentKey string, x T) {
	// IsRecording gates the SetAttributes call: a non-recording span (noop or
	// sampled-out) drops attributes anyway, and skipping the call avoids
	// allocating the variadic KeyValue slice on that path.
	if span != nil && span.IsRecording() {
		span.SetAttributes(keyValueForValue(attachmentKey, x))
	}
}

// ServicePermissionChecker is a minimal interface for attaching permission state to spans.
// Export it so the app can adapt authorization.ServiceRolePermissionChecker.
type ServicePermissionChecker interface {
	IsServiceAdmin() bool
}

// SessionContextDataForTracing is a minimal interface for attaching session context to spans.
// Export it so the app can adapt sessions.ContextData.
type SessionContextDataForTracing interface {
	GetUserID() string
	GetServicePermissions() ServicePermissionChecker
	GetActiveAccountID() string
}

// AttachSessionContextDataToSpan provides a consistent way to attach a SessionContextData object to a span.
func AttachSessionContextDataToSpan(span trace.Span, sessionCtxData SessionContextDataForTracing) {
	if sessionCtxData != nil {
		AttachToSpan(span, keys.RequesterIDKey, sessionCtxData.GetUserID())
		AttachToSpan(span, keys.ActiveAccountIDKey, sessionCtxData.GetActiveAccountID())
		if servicePerms := sessionCtxData.GetServicePermissions(); servicePerms != nil {
			AttachToSpan(span, keys.UserIsServiceAdminKey, servicePerms.IsServiceAdmin())
		}
	}
}

// redactedHeaderValue replaces the value of any header attached to a span that
// is not in recordedHeaders, so the span still says the header was sent.
const redactedHeaderValue = "[REDACTED]"

// recordedHeaders holds the canonicalized names of the headers whose values may
// be attached to a span. Every other header is recorded as present and nothing
// more.
//
// It is an allowlist because a denylist fails open: it protects the
// credentials somebody thought to name, and ships every vendor's
// X-Whatever-Signature and every proxy's session header nobody did. These are
// the headers that describe a message's shape rather than who sent it. Referer
// and Location are left out because each carries a URL, and a URL's query is
// where a token travels.
var recordedHeaders = map[string]struct{}{
	"Accept":           {},
	"Accept-Encoding":  {},
	"Accept-Language":  {},
	"Cache-Control":    {},
	"Content-Encoding": {},
	"Content-Language": {},
	"Content-Length":   {},
	"Content-Type":     {},
	"Date":             {},
	"Etag":             {},
	"Expires":          {},
	"Last-Modified":    {},
	"Retry-After":      {},
	"User-Agent":       {},
	"Vary":             {},
}

// recording reports whether span will keep anything attached to it.
//
// AttachToSpan makes this check too, but per attribute and therefore too late
// for the composite attachers below: by the time it runs they have already
// formatted a key, parsed a user agent, or stringified a URL to produce the
// value it is about to discard. Asking once, before any of that, is what makes
// a non-recording span actually free rather than merely silent.
//
// The distinction matters most where it is least visible. A sampled-out span is
// not recording, so on a service sampling at ten percent this guard is the
// difference between doing this work on every request and doing it on one in
// ten.
func recording(span trace.Span) bool {
	return span != nil && span.IsRecording()
}

// attachHeadersToSpan attaches HTTP headers to a span, recording the values of
// the headers in recordedHeaders and only the presence of every other one.
func attachHeadersToSpan(span trace.Span, prefix string, header http.Header) {
	if !recording(span) {
		return
	}

	for k, v := range header {
		key := fmt.Sprintf("%s.%s", prefix, k)
		if _, recorded := recordedHeaders[http.CanonicalHeaderKey(k)]; !recorded {
			AttachToSpan(span, key, redactedHeaderValue)
			continue
		}

		AttachToSpan(span, key, v)
	}
}

// AttachRequestToSpan attaches a given HTTP request to a span.
//
// The URL is recorded as its scheme, host and path (logging.RedactedURL): the
// userinfo and the query are left out, because they are where a password, an
// authorization code or an API key travels, and a trace backend is retained and
// widely read. Headers are recorded as attachHeadersToSpan describes.
func AttachRequestToSpan(span trace.Span, req *http.Request) {
	if req != nil && recording(span) {
		if req.URL != nil {
			AttachToSpan(span, keys.RequestURIKey, logging.RedactedURL(req.URL))
		}
		AttachToSpan(span, keys.RequestMethodKey, req.Method)
		AttachUserAgentDataToSpan(span, req)

		attachHeadersToSpan(span, keys.RequestHeadersKey, req.Header)
	}
}

// AttachResponseToSpan attaches a given *http.Response to a span.
func AttachResponseToSpan(span trace.Span, res *http.Response) {
	if res != nil && recording(span) {
		AttachRequestToSpan(span, res.Request)
		span.SetAttributes(attribute.Int(keys.ResponseStatusKey, res.StatusCode))

		attachHeadersToSpan(span, keys.ResponseHeadersKey, res.Header)
	}
}

// AttachErrorToSpan attaches a given error to a span.
//
// Like every other attacher here it tolerates a nil or non-recording span. It
// was the one that did not, which made it the only one whose contract changed
// depending on whether the caller had a span — and error paths are exactly where
// callers are least likely to have checked.
func AttachErrorToSpan(span trace.Span, description string, err error) {
	if err != nil && recording(span) {
		span.SetStatus(codes.Error, description)
		span.RecordError(
			err,
			trace.WithStackTrace(true),
			trace.WithTimestamp(time.Now()),
			trace.WithAttributes(attribute.String("error.description", description)),
		)
	}
}

// AttachUserAgentDataToSpan attaches a request's user-agent details to a span.
func AttachUserAgentDataToSpan(span trace.Span, req *http.Request) {
	// Checked before the parse, not after: useragent.New does real work to
	// produce values a non-recording span would drop.
	if !recording(span) {
		return
	}

	header := req.Header.Get("User-Agent")
	ua := useragent.New(header)

	if ua != nil {
		AttachToSpan(span, keys.UserAgentOSKey, ua.OS())
		AttachToSpan(span, keys.UserAgentMobileKey, ua.Mobile())
		AttachToSpan(span, keys.UserAgentBotKey, ua.Bot())
	}
}
