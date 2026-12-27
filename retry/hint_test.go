package retry

import (
	"errors"
	"fmt"
	"testing"
	"time"

	"github.com/shoenig/test"
	"github.com/shoenig/test/must"
)

type throttledError struct{ after time.Duration }

func (throttledError) Error() string { return "throttled" }

func (e throttledError) RetryAfter() time.Duration { return e.after }

func TestAfter(T *testing.T) {
	T.Parallel()

	T.Run("attaches a hint and changes nothing else", func(t *testing.T) {
		t.Parallel()

		sentinel := errors.New("busy")
		err := After(sentinel, 2*time.Second)

		must.ErrorIs(t, err, sentinel)
		test.EqOp(t, sentinel.Error(), err.Error())

		delay, ok := HintedDelay(err)
		test.True(t, ok)
		test.EqOp(t, 2*time.Second, delay)
	})

	T.Run("nil stays nil", func(t *testing.T) {
		t.Parallel()

		test.NoError(t, After(nil, time.Second))
	})
}

func TestHintedDelay(T *testing.T) {
	T.Parallel()

	T.Run("reads a wrapped error's own method", func(t *testing.T) {
		t.Parallel()

		delay, ok := HintedDelay(fmt.Errorf("calling: %w", throttledError{after: time.Minute}))
		test.True(t, ok)
		test.EqOp(t, time.Minute, delay)
	})

	T.Run("the outermost hint wins", func(t *testing.T) {
		t.Parallel()

		delay, ok := HintedDelay(After(throttledError{after: time.Minute}, time.Second))
		test.True(t, ok)
		test.EqOp(t, time.Second, delay)
	})

	T.Run("no hint", func(t *testing.T) {
		t.Parallel()

		for _, err := range []error{
			nil,
			errors.New("busy"),
			throttledError{},
			throttledError{after: -time.Second},
		} {
			delay, ok := HintedDelay(err)
			test.False(t, ok)
			test.EqOp(t, time.Duration(0), delay)
		}
	})
}
