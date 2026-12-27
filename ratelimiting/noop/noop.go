// Package noop is the ratelimiting.RateLimiter that never limits: Allow
// allows every key, and there is no counter, window, or store behind it to
// consult.
//
// Choosing it moves the protection elsewhere rather than deciding it is not
// needed — to an ingress, an API gateway, or the upstream's own limits —
// because the endpoints wired through it now accept whatever load arrives. It
// is also what a single-process local run wants, where a shared limiter would
// mean standing up Redis in order to throttle one developer.
//
// ratelimiting/config builds it for the "noop" provider name, which has to be
// chosen: an unrecognized name is errors.ErrUnknownProvider, not an open door.
package noop

import (
	"context"

	"github.com/primandproper/primitives-go/v3/ratelimiting"
)

var _ ratelimiting.RateLimiter = (*RateLimiter)(nil)

// RateLimiter always allows requests.
type RateLimiter struct{}

// Allow always allows the request, whatever its cost. The Decision states no
// limit, because there is none.
func (n *RateLimiter) Allow(context.Context, string, ...ratelimiting.AllowOption) (ratelimiting.Decision, error) {
	return ratelimiting.Decision{Allowed: true}, nil
}

// Close is a no-op.
func (n *RateLimiter) Close() error {
	return nil
}

// Shutdown is Close under the name a do container calls.
func (n *RateLimiter) Shutdown(context.Context) error {
	return n.Close()
}

// NewRateLimiter returns a RateLimiter that never limits.
func NewRateLimiter() *RateLimiter {
	return &RateLimiter{}
}
