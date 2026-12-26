package nilcheck

import (
	"testing"

	"github.com/shoenig/test"
)

func TestIsNil(T *testing.T) {
	T.Parallel()

	T.Run("absent values", func(t *testing.T) {
		t.Parallel()

		test.True(t, IsNil(nil))
		test.True(t, IsNil((*int)(nil)))
		test.True(t, IsNil((func())(nil)))
		test.True(t, IsNil(map[string]int(nil)))
	})

	T.Run("present values", func(t *testing.T) {
		t.Parallel()

		test.False(t, IsNil(new(int)))
		test.False(t, IsNil(0))
		test.False(t, IsNil(struct{}{}))
		test.False(t, IsNil(map[string]int{}))
	})
}
