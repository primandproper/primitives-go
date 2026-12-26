package requesttimeout

import (
	"context"
	"errors"
	"net/http"
	"net/http/httptest"
	"testing"
	"testing/synctest"
	"time"

	"github.com/shoenig/test"
)

type valueKey struct{}

// withValue stands for the middleware between a timeout and the route, which
// adds spans and IDs to the context.
func withValue(next http.Handler) http.Handler {
	return http.HandlerFunc(func(res http.ResponseWriter, req *http.Request) {
		next.ServeHTTP(res, req.WithContext(context.WithValue(req.Context(), valueKey{}, "kept")))
	})
}

func TestTimeouts(T *testing.T) {
	T.Parallel()

	for _, tc := range []struct {
		wrap     func(http.Handler) http.Handler
		name     string
		work     time.Duration
		expected int
	}{
		{name: "within the limit", work: time.Second, expected: http.StatusOK, wrap: Limit(time.Minute)},
		{name: "over the limit", work: time.Hour, expected: http.StatusGatewayTimeout, wrap: Limit(time.Minute)},
		{name: "no limit", work: time.Hour, expected: http.StatusOK, wrap: Limit(0)},
		{
			name: "a replaced limit does not apply", work: time.Hour, expected: http.StatusOK,
			wrap: func(h http.Handler) http.Handler { return Limit(time.Minute)(withValue(Replace(0)(h))) },
		},
		{
			name: "a longer replacement", work: 30 * time.Minute, expected: http.StatusOK,
			wrap: func(h http.Handler) http.Handler { return Limit(time.Minute)(Replace(time.Hour)(h)) },
		},
		{
			name: "over the replacement", work: 2 * time.Hour, expected: http.StatusGatewayTimeout,
			wrap: func(h http.Handler) http.Handler { return Limit(time.Minute)(Replace(time.Hour)(h)) },
		},
		{
			name: "a shorter replacement", work: 30 * time.Second, expected: http.StatusGatewayTimeout,
			wrap: func(h http.Handler) http.Handler { return Limit(time.Minute)(Replace(time.Second)(h)) },
		},
		{
			name: "the innermost replacement wins", work: time.Hour, expected: http.StatusOK,
			wrap: func(h http.Handler) http.Handler {
				return Limit(time.Minute)(Replace(time.Second)(withValue(Replace(0)(h))))
			},
		},
		{name: "nothing to replace", work: time.Hour, expected: http.StatusGatewayTimeout, wrap: Replace(time.Minute)},
	} {
		T.Run(tc.name, func(t *testing.T) {
			t.Parallel()

			synctest.Test(t, func(t *testing.T) {
				h := tc.wrap(http.HandlerFunc(func(res http.ResponseWriter, req *http.Request) {
					select {
					case <-req.Context().Done():
						test.ErrorIs(t, req.Context().Err(), context.DeadlineExceeded)
					case <-time.After(tc.work):
						res.WriteHeader(http.StatusOK)
					}
				}))

				res := httptest.NewRecorder()
				h.ServeHTTP(res, httptest.NewRequestWithContext(t.Context(), http.MethodGet, "/", http.NoBody))

				test.EqOp(t, tc.expected, res.Code)
			})
		})
	}
}

func TestReplace(T *testing.T) {
	T.Parallel()

	T.Run("keeps context values and the client's cancellation", func(t *testing.T) {
		t.Parallel()

		ctx, disconnect := context.WithCancel(t.Context())
		defer disconnect()

		h := Limit(time.Minute)(withValue(Replace(0)(http.HandlerFunc(func(_ http.ResponseWriter, req *http.Request) {
			reqCtx := req.Context()

			_, hasDeadline := reqCtx.Deadline()
			test.False(t, hasDeadline)
			test.Eq[any](t, "kept", reqCtx.Value(valueKey{}))

			// Derived the way a handler's own calls derive theirs.
			derived, cancel := context.WithCancel(reqCtx)
			defer cancel()

			disconnect()
			<-derived.Done()
			test.ErrorIs(t, derived.Err(), context.Canceled)
		}))))

		h.ServeHTTP(httptest.NewRecorder(), httptest.NewRequestWithContext(ctx, http.MethodGet, "/", http.NoBody))
	})

	T.Run("the cause is the client's, not the replaced timeout's", func(t *testing.T) {
		t.Parallel()

		synctest.Test(t, func(t *testing.T) {
			ctx, disconnect := context.WithCancelCause(t.Context())
			gone := errors.New("client went away")

			h := Limit(time.Minute)(withValue(Replace(0)(http.HandlerFunc(func(_ http.ResponseWriter, req *http.Request) {
				derived, cancel := context.WithCancel(req.Context())
				defer cancel()

				time.Sleep(time.Hour)
				test.NoError(t, context.Cause(req.Context()))

				disconnect(gone)
				<-derived.Done()

				test.ErrorIs(t, context.Cause(req.Context()), gone)
				test.ErrorIs(t, context.Cause(derived), gone)
			}))))

			h.ServeHTTP(httptest.NewRecorder(), httptest.NewRequestWithContext(ctx, http.MethodGet, "/", http.NoBody))
		})
	})
}
