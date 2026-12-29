// Package ratelimitfields renders a ratelimiting.Decision as the values of the
// RateLimit-Limit, RateLimit-Remaining and RateLimit-Reset fields.
//
// ratelimiting/http sends them as headers and ratelimiting/grpc as metadata. The
// rounding lives here once, so a client sees the same numbers on either.
package ratelimitfields

import (
	"strconv"
	"time"

	"github.com/primandproper/primitives-go/v3/ratelimiting"
)

// Fields holds the rendered values.
type Fields struct {
	// Limit is the limit.
	Limit string
	// Remaining is what is left of it.
	Remaining string
	// Reset is the whole seconds until the limit is fully available again, or
	// empty when the decision does not say.
	Reset string
}

// New renders decision as of now. It reports false when the decision states no
// limit, in which case there is nothing to send.
func New(decision *ratelimiting.Decision, now time.Time) (Fields, bool) {
	if decision.Limit <= 0 {
		return Fields{}, false
	}

	fields := Fields{
		Limit:     strconv.FormatInt(decision.Limit, 10),
		Remaining: strconv.FormatInt(max(decision.Remaining, 0), 10),
	}

	if !decision.ResetAt.IsZero() {
		// RetryAfter was measured when the decision was made and ResetAt is
		// measured now, a little later. Rounding can then put the reset a second
		// before the retry, which would be a contradiction.
		reset := max(Seconds(decision.ResetAt.Sub(now)), Seconds(decision.RetryAfter))
		fields.Reset = strconv.FormatInt(reset, 10)
	}

	return fields, true
}

// Seconds rounds d up to whole seconds, and a negative d to zero. Rounding down
// would send a client back before the time it was told to wait for.
func Seconds(d time.Duration) int64 {
	if d <= 0 {
		return 0
	}

	seconds := int64(d / time.Second)
	if d%time.Second > 0 {
		seconds++
	}

	return seconds
}
