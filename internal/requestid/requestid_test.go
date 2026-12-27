package requestid

import (
	"testing"

	"github.com/shoenig/test"
)

func TestFromContext(T *testing.T) {
	T.Parallel()

	T.Run("returns the stored ID", func(t *testing.T) {
		t.Parallel()

		test.EqOp(t, "req-123", FromContext(WithID(t.Context(), "req-123")))
	})

	T.Run("empty without one", func(t *testing.T) {
		t.Parallel()

		test.EqOp(t, "", FromContext(t.Context()))
	})
}
