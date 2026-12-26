package routing

import (
	"time"

	"github.com/primandproper/primitives-go/v3/internal/requesttimeout"
)

// DefaultRequestTimeout is how long a request may run on this module's backends
// when neither the backend nor the route says otherwise.
const DefaultRequestTimeout = 120 * time.Second

// RequestTimeout is a route's own timeout, as middleware, in place of the one
// its backend applies to every request. Zero or less is no timeout, which is
// what a server-sent-events or long-poll route wants:
//
//	r.Handle(http.MethodGet, "/events", stream, routing.RequestTimeout(0))
//
//	routing.Get(r, "/export", export, routing.WithMiddleware(routing.RequestTimeout(10*time.Minute)))
//
// It is per-route middleware: passed to Router.Use it replaces the timeout for
// every route. The time is counted from when it runs. A deadline that middleware
// from Router.Use put on the request's context is dropped along with the
// backend's, but the client disconnecting still cancels the context.
//
// A timeout cancels the request's context, and a handler that ignores its
// context is not interrupted. The server's own write timeout is separate:
// server/http's Config.WriteTimeout has to be longer than the longest response.
func RequestTimeout(d time.Duration) Middleware {
	return requesttimeout.Replace(d)
}
