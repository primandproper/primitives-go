package messagequeue

import (
	"context"
	"testing"

	"github.com/shoenig/test"
	"github.com/shoenig/test/must"
)

func TestNewConsumerOptions(T *testing.T) {
	T.Parallel()

	T.Run("is serial by default", func(t *testing.T) {
		t.Parallel()

		actual, err := NewConsumerOptions(nil)
		must.NoError(t, err)
		test.EqOp(t, 1, actual.Concurrency)
		test.Nil(t, actual.ErrorHandler)
	})

	T.Run("with both options", func(t *testing.T) {
		t.Parallel()

		actual, err := NewConsumerOptions(WithConcurrency(4), WithErrorHandler(func(context.Context, Message, error) {}))
		must.NoError(t, err)
		test.EqOp(t, 4, actual.Concurrency)
		test.NotNil(t, actual.ErrorHandler)
	})

	T.Run("refuses a concurrency below one", func(t *testing.T) {
		t.Parallel()

		for _, n := range []int{0, -1} {
			actual, err := NewConsumerOptions(WithConcurrency(n))
			test.ErrorIs(t, err, ErrInvalidConcurrency)
			test.Nil(t, actual)
		}
	})
}
