package circuitbreaking

import (
	"context"
	stderrors "errors"
)

// Report records what err says about the backend behind breaker. Call it exactly
// once for every call the breaker let through, on every path out of that call:
// a breaker that limits how many trial calls a half-open circuit admits counts
// one as outstanding until it hears an outcome, so a path that reports nothing
// can leave the circuit refusing long after the backend has recovered.
//
//   - A nil err is a success.
//   - An err any of the answered predicates accepts is a success. Pass one for
//     each error that proves the backend answered: a missing key, a lock token
//     that no longer matches. A nil predicate is ignored.
//   - context.Canceled is a success. The caller gave up, which is no evidence
//     against the backend, and success is the only outcome CircuitBreaker has
//     that hands the call back without counting against it.
//   - Anything else is a failure, context.DeadlineExceeded included: a backend
//     that did not answer in time is what a breaker is for.
//
// Cancellation is recognized by errors.Is. Where a client library flattens its
// errors to text, or returns the context's cause in place of its error, report
// errors.Join(err, ctx.Err()) instead of err.
func Report(breaker CircuitBreaker, err error, answered ...func(error) bool) {
	if err == nil || stderrors.Is(err, context.Canceled) {
		breaker.Succeeded()
		return
	}

	for _, accepts := range answered {
		if accepts != nil && accepts(err) {
			breaker.Succeeded()
			return
		}
	}

	breaker.Failed()
}
