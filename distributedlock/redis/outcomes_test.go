package redis

import (
	"context"
	"testing"
	"time"

	"github.com/primandproper/primitives-go/v3/distributedlock"

	"github.com/shoenig/test"
	"github.com/shoenig/test/must"
)

func TestLocker_ReportsOneOutcomePerCall(T *testing.T) {
	T.Parallel()

	operations := map[string]func(context.Context, *Locker) error{
		"Acquire": func(ctx context.Context, l *Locker) error {
			_, err := l.Acquire(ctx, "k", time.Minute)
			return err
		},
		"Release": func(ctx context.Context, l *Locker) error {
			return (&lock{locker: l, key: "k", fullKey: "lock:k", token: "t"}).Release(ctx)
		},
		"Refresh": func(ctx context.Context, l *Locker) error {
			return (&lock{locker: l, key: "k", fullKey: "lock:k", token: "t"}).Refresh(ctx, time.Minute)
		},
	}

	for name, call := range operations {
		notHeld := distributedlock.ErrLockNotHeld
		if name == "Acquire" {
			notHeld = distributedlock.ErrLockNotAcquired
		}

		for _, tc := range []struct {
			err      error
			wantErr  error
			name     string
			failures int
		}{
			{name: "canceled by the caller", err: context.Canceled, wantErr: context.Canceled},
			{name: "timed out", err: context.DeadlineExceeded, wantErr: context.DeadlineExceeded, failures: 5},
			// The fake answers 0 to every script: somebody else's token is on the key.
			{name: "token mismatch", wantErr: notHeld},
		} {
			T.Run(name+" "+tc.name, func(t *testing.T) {
				t.Parallel()

				cb, _ := newTrippableBreaker()
				l := newUnitLocker(t, &fakeRedisClient{acquireErr: tc.err, evalErr: tc.err}, cb)

				for range 5 {
					must.ErrorIs(t, call(t.Context(), l), tc.wantErr)
				}

				test.SliceLen(t, tc.failures, cb.FailedCalls())
				test.SliceLen(t, 5-tc.failures, cb.SucceededCalls())
			})
		}
	}
}
