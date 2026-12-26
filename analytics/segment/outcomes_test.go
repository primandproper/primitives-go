package segment

import (
	"errors"
	"math"
	"strings"
	"testing"

	circuitbreakingmock "github.com/primandproper/primitives-go/v3/circuitbreaking/mock"

	segment "github.com/segmentio/analytics-go/v3"
	"github.com/shoenig/test"
	"github.com/shoenig/test/must"
)

// None of these messages leaves the process, so the endpoint is never contacted.
func TestEventReporter_UnsentMessageIsNotAFailure(T *testing.T) {
	T.Parallel()

	for _, tc := range []struct {
		call     func(*testing.T, *EventReporter) error
		name     string
		accepted bool
	}{
		{name: "user without an ID", call: func(t *testing.T, r *EventReporter) error {
			t.Helper()
			return r.AddUser(t.Context(), "", nil)
		}},
		{name: "event without a user ID", call: func(t *testing.T, r *EventReporter) error {
			t.Helper()
			return r.EventOccurred(t.Context(), "event", "", nil)
		}},
		{name: "anonymous event without an ID", call: func(t *testing.T, r *EventReporter) error {
			t.Helper()
			return r.EventOccurredAnonymous(t.Context(), "event", "", nil)
		}},
		{name: "property of an unsupported type", accepted: true, call: withProperty(make(chan int))},
		{name: "property of an unsupported value", accepted: true, call: withProperty(math.NaN())},
		{name: "property whose marshaler fails", accepted: true, call: withProperty(unmarshalable{})},
		{name: "message over the size limit", accepted: true, call: withProperty(strings.Repeat("a", 1<<20))},
	} {
		T.Run(tc.name, func(t *testing.T) {
			t.Parallel()

			cb := &circuitbreakingmock.CircuitBreakerMock{
				CannotProceedFunc: func() bool { return false },
				SucceededFunc:     func() {},
				FailedFunc:        func() {},
			}
			r, err := NewEventReporter(t.Name(), cb)
			must.NoError(t, err)

			err = tc.call(t, r)
			if tc.accepted {
				must.NoError(t, err)
			} else {
				must.Error(t, err)
			}
			// Close returns once the delivery callbacks have run.
			must.NoError(t, r.Close(t.Context()))

			test.SliceLen(t, 1, cb.SucceededCalls())
			test.SliceLen(t, 0, cb.FailedCalls())
		})
	}
}

func TestIsUnsendable(T *testing.T) {
	T.Parallel()

	T.Run("a full send queue is evidence against the backend", func(t *testing.T) {
		t.Parallel()

		test.False(t, isUnsendable(segment.ErrTooManyRequests))
	})
}

func withProperty(value any) func(*testing.T, *EventReporter) error {
	return func(t *testing.T, r *EventReporter) error {
		t.Helper()
		return r.EventOccurred(t.Context(), "event", "user", map[string]any{"property": value})
	}
}

type unmarshalable struct{}

func (unmarshalable) MarshalJSON() ([]byte, error) { return nil, errors.New("will not marshal") }
