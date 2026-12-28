package lookup

import (
	"testing"

	"github.com/shoenig/test"
)

func TestAccessToken_Hash(T *testing.T) {
	T.Parallel()

	T.Run("returns the hash it was built with", func(t *testing.T) {
		t.Parallel()

		test.EqOp(t, "digest", NewAccessToken("digest").Hash())
	})

	T.Run("the zero value names nothing", func(t *testing.T) {
		t.Parallel()

		test.EqOp(t, "", AccessToken{}.Hash())
	})
}
