package retry

import (
	"errors"
	"time"
)

// afterError is an error with a delay hint attached. After builds one.
type afterError struct {
	err   error
	after time.Duration
}

func (e *afterError) Error() string { return e.err.Error() }

func (e *afterError) Unwrap() error { return e.err }

// RetryAfter is the method HintedDelay looks for.
func (e *afterError) RetryAfter() time.Duration { return e.after }

// After attaches a delay hint to err: the next wait should be at least d. The
// message is err's own, and errors.Is and errors.As still see through to it.
//
// It is for an operation that was told when to come back by something this
// module does not already read. An error type that carries its own hint does not
// need it, only a method RetryAfter() time.Duration.
//
// A nil err stays nil. A d that is not positive asks for nothing, and hides any
// hint err already carried.
func After(err error, d time.Duration) error {
	if err == nil {
		return nil
	}

	return &afterError{err: err, after: d}
}

// HintedDelay reports how long err asks a retry loop to wait, and whether it
// asks at all.
//
// The hint is read from the first error in the chain, in errors.As order, with
// a method RetryAfter() time.Duration. One that is not positive is no hint,
// which is what lets a type declare the method and answer zero when the server
// said nothing.
//
// It is uncapped. The policies in retry/config hold it to MaxDelay; a caller
// writing its own loop applies its own ceiling, since the value usually came
// from another process.
func HintedDelay(err error) (time.Duration, bool) {
	hinted, ok := errors.AsType[interface {
		error
		RetryAfter() time.Duration
	}](err)
	if !ok {
		return 0, false
	}

	if after := hinted.RetryAfter(); after > 0 {
		return after, true
	}

	return 0, false
}
