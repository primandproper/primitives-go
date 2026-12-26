package circuitbreaking_test

import (
	"context"
	"errors"
	"fmt"
	"testing"

	"github.com/primandproper/primitives-go/v3/circuitbreaking"
	circuitbreakingmock "github.com/primandproper/primitives-go/v3/circuitbreaking/mock"

	"github.com/shoenig/test"
)

func TestReport(T *testing.T) {
	T.Parallel()

	errNotFound := errors.New("not found")
	isNotFound := func(err error) bool { return errors.Is(err, errNotFound) }
	never := func(error) bool { return false }

	for _, tc := range []struct {
		err      error
		name     string
		answered []func(error) bool
		failed   bool
	}{
		{name: "nil"},
		{name: "canceled", err: context.Canceled},
		{name: "wrapped cancellation", err: fmt.Errorf("getting: %w", context.Canceled)},
		{name: "flattened error joined with its context's", err: errors.Join(errors.New("getting: context canceled"), context.Canceled)},
		{name: "deadline exceeded", err: context.DeadlineExceeded, failed: true},
		{name: "any other error", err: errors.New("connection refused"), failed: true},
		{name: "answered", err: fmt.Errorf("getting: %w", errNotFound), answered: []func(error) bool{isNotFound}},
		{name: "answered by a later predicate", err: errNotFound, answered: []func(error) bool{nil, never, isNotFound}},
		{name: "no predicate accepts", err: errors.New("connection refused"), answered: []func(error) bool{nil, isNotFound}, failed: true},
	} {
		T.Run(tc.name, func(t *testing.T) {
			t.Parallel()

			cb := &circuitbreakingmock.CircuitBreakerMock{SucceededFunc: func() {}, FailedFunc: func() {}}

			circuitbreaking.Report(cb, tc.err, tc.answered...)

			failures, successes := 0, 1
			if tc.failed {
				failures, successes = 1, 0
			}
			test.SliceLen(t, failures, cb.FailedCalls())
			test.SliceLen(t, successes, cb.SucceededCalls())
		})
	}
}
