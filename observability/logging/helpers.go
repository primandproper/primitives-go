package logging

import (
	"maps"
	"net/http"
	"net/url"
	"slices"

	"github.com/primandproper/primitives-go/v3/internal/requestid"

	"go.opentelemetry.io/otel/trace"
)

// SpanInfo holds span and trace IDs extracted from a trace.Span.
type SpanInfo struct {
	SpanID  string
	TraceID string
}

// ExtractSpanInfo extracts span and trace IDs from a trace.Span. A nil span
// yields a zero-value SpanInfo rather than panicking, so WithSpan(nil) is safe.
func ExtractSpanInfo(span trace.Span) SpanInfo {
	if span == nil {
		return SpanInfo{}
	}

	spanCtx := span.SpanContext()
	return SpanInfo{
		SpanID:  spanCtx.SpanID().String(),
		TraceID: spanCtx.TraceID().String(),
	}
}

// RequestInfo holds HTTP request metadata extracted for logging.
//
// It carries the query's parameter names and never its values. A query string
// is where an OAuth authorization code, a magic-link token, a vendor API key or
// a signed URL's signature travels, and a log line is the wrong place for any
// of them: it is retained, shipped to a collector, and read by people who were
// never meant to hold the credential. The names keep "which variant of this
// endpoint was hit" answerable. There is deliberately no field a backend could
// put the raw query in.
type RequestInfo struct {
	Method    string
	Path      string
	RequestID string
	// QueryKeys is the query's distinct parameter names, sorted. A pair that
	// does not parse as a query parameter is left out rather than recorded
	// raw, so a malformed query cannot smuggle its value through.
	QueryKeys []string
}

// ExtractRequestInfo extracts logging-relevant fields from an HTTP request.
//
// A nil requestIDFunc reads the ID the routing backends' middleware put in the
// request's context. That is every backend's default, so a request served by
// one of those routers is logged with its ID and no wiring. An outgoing request
// built with a handler's context carries the ID of the request being handled.
func ExtractRequestInfo(req *http.Request, requestIDFunc RequestIDFunc) RequestInfo {
	var info RequestInfo
	if req == nil {
		return info
	}

	info.Method = req.Method

	if req.URL != nil {
		info.Path = req.URL.Path
		info.QueryKeys = queryKeys(req.URL.RawQuery)
	}

	if requestIDFunc == nil {
		requestIDFunc = requestIDFromContext
	}

	info.RequestID = requestIDFunc(req)

	return info
}

// requestIDFromContext is the default RequestIDFunc.
func requestIDFromContext(req *http.Request) string {
	return requestid.FromContext(req.Context())
}

// queryKeys returns the distinct parameter names of rawQuery, sorted, or nil
// for a query with none.
//
// The parse error is ignored on purpose. url.ParseQuery skips a pair it cannot
// decode and keeps going, so what it returns is every name that did parse, and
// the pair that did not is exactly the one whose bytes must not be guessed at.
func queryKeys(rawQuery string) []string {
	if rawQuery == "" {
		return nil
	}

	values, _ := url.ParseQuery(rawQuery) //nolint:errcheck // a pair that does not parse is dropped, which is the point.
	if len(values) == 0 {
		return nil
	}

	return slices.Sorted(maps.Keys(values))
}

// RedactedURL renders u as its scheme, host and path: no userinfo, no query and
// no fragment. It is the form of a URL that is safe to put in a log line, a
// span attribute or an error message, because the parts it leaves out are where
// a password, a token or a signature travels. A server-side request URL, which
// carries only a path, renders as that path. A nil URL renders as "".
func RedactedURL(u *url.URL) string {
	if u == nil {
		return ""
	}

	redacted := url.URL{
		Scheme:  u.Scheme,
		Host:    u.Host,
		Path:    u.Path,
		RawPath: u.RawPath,
	}

	return redacted.String()
}
