// Package requesttimeout bounds how long a request's context lives, and lets a
// route replace the bound that was put on it further out.
//
// It is beneath both routing, which exports the replacement, and the routing
// backends, which install the bound.
package requesttimeout

import (
	"context"
	"net/http"
	"sync/atomic"
	"time"
)

type scopeKey struct{}

// scope is one timeout in force on a request.
type scope struct {
	base     context.Context //nolint:containedctx // what a replacement goes back to: the request as it was before this timeout.
	replaced atomic.Bool
}

// replacementContext lives as long as Context and holds the values of values,
// so it drops a deadline without dropping the span and request ID added since.
type replacementContext struct {
	context.Context
	values context.Context //nolint:containedctx // read only for its values.
}

// Value implements context.Context. values has to be detached from its own
// cancellation, because the context package looks up what canceled a context as
// a value: context.Cause would otherwise blame the timeout that was dropped.
func (c replacementContext) Value(key any) any {
	if value := c.values.Value(key); value != nil {
		return value
	}

	return c.Context.Value(key)
}

// Limit builds a middleware that cancels a request's context after d, and
// answers 504 if the handler then returns without having responded. A d of zero
// or less is no timeout.
func Limit(d time.Duration) func(http.Handler) http.Handler {
	return func(next http.Handler) http.Handler {
		return http.HandlerFunc(func(res http.ResponseWriter, req *http.Request) {
			serve(req.Context(), d, next, res, req)
		})
	}
}

// Replace builds a middleware that puts a timeout of d, counted from when it
// runs, in place of the one the innermost Limit or Replace put on the request.
// Any deadline or cancellation added between the two is dropped with it. The
// client disconnecting still cancels the context.
//
// With no timeout to replace, it is Limit.
func Replace(d time.Duration) func(http.Handler) http.Handler {
	return func(next http.Handler) http.Handler {
		return http.HandlerFunc(func(res http.ResponseWriter, req *http.Request) {
			serve(withoutTimeout(req.Context()), d, next, res, req)
		})
	}
}

// withoutTimeout takes the innermost timeout off ctx, and stops the middleware
// that applied it from answering for the request.
func withoutTimeout(ctx context.Context) context.Context {
	outer, ok := ctx.Value(scopeKey{}).(*scope)
	if !ok {
		return ctx
	}

	outer.replaced.Store(true)

	return replacementContext{Context: outer.base, values: context.WithoutCancel(ctx)}
}

func serve(base context.Context, d time.Duration, next http.Handler, res http.ResponseWriter, req *http.Request) {
	current := &scope{base: base}
	ctx := context.WithValue(base, scopeKey{}, current)

	if d <= 0 {
		next.ServeHTTP(res, req.WithContext(ctx))

		return
	}

	ctx, cancel := context.WithTimeout(ctx, d)

	defer func() {
		cancel()

		// A replaced timeout has nothing to say about how long the route took.
		if !current.replaced.Load() && ctx.Err() == context.DeadlineExceeded {
			res.WriteHeader(http.StatusGatewayTimeout)
		}
	}()

	next.ServeHTTP(res, req.WithContext(ctx))
}
