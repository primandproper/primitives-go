package grpc

import (
	"time"

	"google.golang.org/genproto/googleapis/rpc/errdetails"
	"google.golang.org/grpc/status"
)

// RetryAfterFromStatus reads the google.rpc.RetryInfo delay a server attached,
// and false when there is none or it is not positive.
//
// UnaryErrorDecodingInterceptor already puts it where a retry.Policy looks. This
// is for a caller without that interceptor, a streaming RPC's included, which
// passes the answer on with retry.After.
func RetryAfterFromStatus(err error) (time.Duration, bool) {
	if err == nil {
		return 0, false
	}

	st, ok := status.FromError(err)
	if !ok {
		return 0, false
	}

	return retryDelay(st)
}

func retryDelay(st *status.Status) (time.Duration, bool) {
	for _, detail := range st.Details() {
		if info, isInfo := detail.(*errdetails.RetryInfo); isInfo {
			if delay := info.GetRetryDelay().AsDuration(); delay > 0 {
				return delay, true
			}
		}
	}

	return 0, false
}

// hintedError is an error that arrived with a RetryInfo, exposing the delay
// through the method retry.HintedDelay looks for.
//
// It is not retry.After because it has to answer GRPCStatus itself:
// status.FromError on a status that is merely wrapped rebuilds its message from
// the wrapper's text, and installing the interceptor would then change what
// status.Convert(err).Message() says.
type hintedError struct {
	err        error
	status     *status.Status
	retryAfter time.Duration
}

func (e *hintedError) Error() string { return e.err.Error() }

func (e *hintedError) Unwrap() error { return e.err }

func (e *hintedError) GRPCStatus() *status.Status { return e.status }

func (e *hintedError) RetryAfter() time.Duration { return e.retryAfter }

// withRetryHint returns err exposing the delay st carries, or err itself when st
// carries none.
func withRetryHint(err error, st *status.Status) error {
	delay, ok := retryDelay(st)
	if !ok {
		return err
	}

	return &hintedError{err: err, status: st, retryAfter: delay}
}
