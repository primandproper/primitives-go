package http

import (
	"net/http"
	"net/http/httptest"
	"testing"

	"github.com/primandproper/primitives-go/v3/idempotency"

	"github.com/shoenig/test"
)

func TestFingerprint(T *testing.T) {
	T.Parallel()

	of := func(t *testing.T, target string) idempotency.Fingerprint {
		t.Helper()

		return fingerprint(httptest.NewRequestWithContext(t.Context(), http.MethodPost, target, http.NoBody), "alice", nil)
	}

	// These are different routes with one decoded path. Found by
	// TestProperty_Fingerprint_SeparatesRequests.
	T.Run("tells an escaped slash from a separator", func(t *testing.T) {
		t.Parallel()

		test.NotEqOp(t, of(t, "/files/a%2Fb"), of(t, "/files/a/b"))
		test.NotEqOp(t, of(t, "/files/a%2fb"), of(t, "/files/a/b"))
		test.NotEqOp(t, of(t, "/files/a%2Fb"), of(t, "/files/a%252Fb"))
	})

	T.Run("ignores how any other character is escaped", func(t *testing.T) {
		t.Parallel()

		test.EqOp(t, of(t, "/files/caf%C3%A9"), of(t, "/files/%63af%c3%a9"))
	})
}
