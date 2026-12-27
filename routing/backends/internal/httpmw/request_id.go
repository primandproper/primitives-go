package httpmw

import (
	"net/http"
	"strings"

	"github.com/primandproper/primitives-go/v3/internal/requestid"

	chimiddleware "github.com/go-chi/chi/v5/middleware"
)

// maxRequestIDLength is the longest client-sent request ID that is kept. UUIDs,
// ULIDs, W3C trace parents and AWS trace headers are all well under it.
const maxRequestIDLength = 128

// AssignRequestID gives every request an ID: the client's X-Request-Id when it
// is one validRequestID accepts, and a generated one otherwise. A refused header
// is removed from the request, so nothing further in can read it.
//
// The ID reaches every log line and is used to correlate them, so it cannot be
// whatever a client cares to send.
func AssignRequestID(next http.Handler) http.Handler {
	next = chimiddleware.RequestID(shareRequestID(next))

	return http.HandlerFunc(func(res http.ResponseWriter, req *http.Request) {
		if id := req.Header.Get(chimiddleware.RequestIDHeader); id != "" && !validRequestID(id) {
			// WithContext copies the request, so the caller's headers are untouched.
			req = req.WithContext(req.Context())
			req.Header = req.Header.Clone()
			req.Header.Del(chimiddleware.RequestIDHeader)
		}

		next.ServeHTTP(res, req)
	})
}

// shareRequestID stores the ID chi's middleware assigned where
// observability/logging reads it, which is not chi's key: see internal/requestid.
func shareRequestID(next http.Handler) http.Handler {
	return http.HandlerFunc(func(res http.ResponseWriter, req *http.Request) {
		next.ServeHTTP(res, req.WithContext(requestid.WithID(req.Context(), RequestID(req))))
	})
}

// validRequestID reports whether id is short enough, and made only of ASCII
// letters, digits and the punctuation that ID formats use.
func validRequestID(id string) bool {
	if len(id) > maxRequestIDLength {
		return false
	}

	for _, c := range []byte(id) {
		isAlphanumeric := ('a' <= c && c <= 'z') || ('A' <= c && c <= 'Z') || ('0' <= c && c <= '9')
		if !isAlphanumeric && !strings.ContainsRune("-_.:;/+=@", rune(c)) {
			return false
		}
	}

	return true
}

// RequestID returns the request ID AssignRequestID gave a request, or "" if it
// has none.
//
// Every backend in this module installs AssignRequestID, which stores the ID
// under chi's context key. Each backend re-exports this under its own name,
// because a caller reaches for it beside the backend they chose rather than in
// an internal package they cannot import.
func RequestID(req *http.Request) string {
	if x, ok := req.Context().Value(chimiddleware.RequestIDKey).(string); ok {
		return x
	}

	return ""
}
