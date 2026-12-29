package httprouter

import (
	"net/http"

	"github.com/primandproper/primitives-go/v3/routing/backends/internal/httpmw"
)

// RequestIDFunc returns the request ID assigned to a request by the backend's
// request-ID middleware, or "" if none is present. A logger from
// observability/logging records the same ID by default, so this is for a caller
// that wants the ID itself.
func RequestIDFunc(req *http.Request) string {
	return httpmw.RequestID(req)
}
