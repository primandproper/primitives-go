// Package requestid is the context key the routing backends' request-ID
// middleware stores an ID under and observability/logging reads it from.
//
// The two share it through here rather than through chi's middleware package,
// whose key the routing backends also set. That package imports net/http/pprof
// and expvar, which register their handlers on http.DefaultServeMux in any
// binary that links them, and every package in this module links logging.
package requestid

import "context"

type contextKey struct{}

// WithID returns a copy of ctx that carries id.
func WithID(ctx context.Context, id string) context.Context {
	return context.WithValue(ctx, contextKey{}, id)
}

// FromContext returns the ID WithID stored in ctx, or "" if there is none.
func FromContext(ctx context.Context) string {
	id, _ := ctx.Value(contextKey{}).(string) //nolint:errcheck // an absent ID is the empty one.

	return id
}
