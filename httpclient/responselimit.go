package httpclient

import (
	"context"
	"fmt"
	"io"
	"math"
	"net/http"
	"sync/atomic"
)

// DefaultMaxResponseBody is the largest successful response body an exchange
// reads when neither the exchange nor its client names a limit: 32 MiB.
const DefaultMaxResponseBody int64 = 32 << 20

// ResponseTooLargeError is a successful response whose body was longer than the
// exchange would read. Match it with errors.As; WithMaxResponseBody moves the
// limit.
type ResponseTooLargeError struct {
	// Method is the request method.
	Method string

	// Path is the request's path, without the host or the query, for the reason
	// StatusError.Path is.
	Path string

	// Limit is the limit in bytes that the body exceeded. How much longer the
	// body was is not known, because it was not read.
	Limit int64
}

func (e *ResponseTooLargeError) Error() string {
	return fmt.Sprintf("%s %s: response body exceeds the limit of %d bytes", e.Method, e.Path, e.Limit)
}

// readResponseBody reads a successful response's body, reading at most one byte
// past limit to learn whether it was exceeded.
func readResponseBody(req *http.Request, resp *http.Response, limit int64) ([]byte, error) {
	bound := limit
	if bound < math.MaxInt64 {
		bound++
	}

	raw, err := io.ReadAll(io.LimitReader(resp.Body, bound))

	// Before the read error: a body already past the limit is too long however
	// the read ended.
	if int64(len(raw)) > limit {
		return nil, &ResponseTooLargeError{Method: req.Method, Path: req.URL.Path, Limit: limit}
	}

	return raw, err
}

// clientLimitKey is the context key an exchange leaves a *atomic.Int64 under,
// for the client's responseLimitTransport to write its limit into.
//
// The exchange holds a Doer, which may be a client wrapped any number of times,
// so it cannot ask the client directly; the request's context is what reaches
// the client through all of them. It is atomic because a Doer may send the
// request from more than one goroutine.
type clientLimitKey struct{}

// withClientLimit returns a context the client can report its limit through,
// and the value it reports it into, which stays zero if it has none.
func withClientLimit(ctx context.Context) (context.Context, *atomic.Int64) {
	limit := &atomic.Int64{}

	return context.WithValue(ctx, clientLimitKey{}, limit), limit
}

// responseLimitTransport tells an exchange the limit its client was built with.
// It leaves the response alone, so a caller streaming a download through
// http.Client.Do is not cut off by a limit meant for buffered reads.
type responseLimitTransport struct {
	base  http.RoundTripper
	limit int64
}

var _ http.RoundTripper = (*responseLimitTransport)(nil)

// RoundTrip reports the limit, then sends the request as it was given.
func (t *responseLimitTransport) RoundTrip(req *http.Request) (*http.Response, error) {
	if limit, ok := req.Context().Value(clientLimitKey{}).(*atomic.Int64); ok {
		limit.Store(t.limit)
	}

	return t.base.RoundTrip(req)
}
