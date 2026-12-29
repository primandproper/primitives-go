package httpclient

import (
	"context"
	"errors"
	"net/http"
	"net/http/httptest"
	"testing"
	"time"

	"github.com/shoenig/test"
	"github.com/shoenig/test/must"
)

// TestBreakerTransport_ReportsOneOutcomePerRequest goes through a real server
// and net/http's own transport, because what a canceled request comes back as is
// net/http's decision and not something a fake can stand in for.
func TestBreakerTransport_ReportsOneOutcomePerRequest(T *testing.T) {
	T.Parallel()

	for _, tc := range []struct {
		// abandon returns a context that ends once the request has been received.
		abandon  func(ctx context.Context, received <-chan struct{}) (context.Context, context.CancelFunc)
		wantErr  error
		name     string
		failures int
	}{
		{
			name:    "canceled by the caller",
			wantErr: context.Canceled,
			abandon: func(ctx context.Context, received <-chan struct{}) (context.Context, context.CancelFunc) {
				ctx, cancel := context.WithCancel(ctx)
				go func() { <-received; cancel() }()

				return ctx, cancel
			},
		},
		{
			name:    "canceled by the caller with a cause",
			wantErr: errHedgeLost,
			abandon: func(ctx context.Context, received <-chan struct{}) (context.Context, context.CancelFunc) {
				ctx, cancel := context.WithCancelCause(ctx)
				go func() { <-received; cancel(errHedgeLost) }()

				return ctx, func() { cancel(nil) }
			},
		},
		{
			name:     "timed out",
			wantErr:  context.DeadlineExceeded,
			failures: 5,
			abandon: func(ctx context.Context, received <-chan struct{}) (context.Context, context.CancelFunc) {
				go func() { <-received }()

				return context.WithTimeout(ctx, 50*time.Millisecond)
			},
		},
	} {
		T.Run(tc.name, func(t *testing.T) {
			t.Parallel()

			received := make(chan struct{})
			done := make(chan struct{})
			server := httptest.NewServer(http.HandlerFunc(func(http.ResponseWriter, *http.Request) {
				received <- struct{}{}
				<-done
			}))
			t.Cleanup(server.Close)
			t.Cleanup(func() { close(done) })

			breaker := closedBreaker()
			client := newClient(t, WithCircuitBreaker(breaker))

			for range 5 {
				ctx, cancel := tc.abandon(t.Context(), received)
				_, err := get(ctx, client, server.URL)
				cancel()
				must.ErrorIs(t, err, tc.wantErr)
			}

			test.SliceLen(t, 5, breaker.CannotProceedCalls())
			test.SliceLen(t, tc.failures, breaker.FailedCalls())
			test.SliceLen(t, 5-tc.failures, breaker.SucceededCalls())
		})
	}
}

var errHedgeLost = errors.New("another request answered first")
