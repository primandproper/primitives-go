package ratelimiting

import (
	"time"

	"github.com/primandproper/primitives-go/v3/errors"
)

// ErrInvalidCost reports that WithCost was given a cost below one. A limiter
// returns it rather than ruling on the request: charging nothing is not a
// request to a limiter, and charging less than nothing would refund tokens.
var ErrInvalidCost = errors.New("rate limit cost must be at least 1")

// Decision is a limiter's whole answer about one request. Every field describes
// the same instant, so a caller can pass them on together without a second
// question whose answer may have moved.
type Decision struct {
	// ResetAt is when the key will have its whole allowance back, provided it
	// spends nothing more. It is on the calling process's clock, whatever clock
	// the limiter counts by, so the time left is ResetAt minus the time now. It
	// is the zero time when the limiter cannot say, or when that never happens.
	ResetAt time.Time
	// Limit is the most the key can spend at once. Zero means the limiter does
	// not state a limit, and that Remaining and ResetAt mean nothing.
	Limit int64
	// Remaining is how much of Limit is left after this request.
	Remaining int64
	// RetryAfter is how long to wait before the same request could be allowed.
	//
	// It is zero when the request was allowed. On a refusal, zero means there is
	// no estimate: the limiter cannot compute one, or no wait would help, as for
	// a cost above Limit. A limiter with no estimate must say so rather than
	// invent one, because clients obey it.
	//
	// It is a floor, not a promise. Nothing reserves the capacity it describes,
	// so another caller may spend it first.
	RetryAfter time.Duration
	// Allowed reports whether the request may proceed. A refused request spends
	// nothing.
	Allowed bool
}

// AllowOptions is what a call to Allow asked for, resolved from its AllowOption
// values. It is exported for RateLimiter implementations; callers of Allow use
// the options.
type AllowOptions struct {
	// Cost is how many tokens the request spends.
	Cost int64
}

// AllowOption adjusts a single call to Allow.
type AllowOption func(*AllowOptions)

// WithCost charges n tokens for the request instead of one. The request is
// allowed only if all n are available, and a refusal spends none of them.
//
// A cost above the limiter's limit is always refused. A cost below one makes
// Allow return ErrInvalidCost.
func WithCost(n int64) AllowOption {
	return func(o *AllowOptions) { o.Cost = n }
}

// NewAllowOptions resolves the options given to Allow, for use by RateLimiter
// implementations. It returns ErrInvalidCost for a cost below one.
func NewAllowOptions(opts ...AllowOption) (AllowOptions, error) {
	resolved := AllowOptions{Cost: 1}

	for _, opt := range opts {
		if opt != nil {
			opt(&resolved)
		}
	}

	if resolved.Cost < 1 {
		return AllowOptions{}, errors.Wrapf(ErrInvalidCost, "cost %d", resolved.Cost)
	}

	return resolved, nil
}
