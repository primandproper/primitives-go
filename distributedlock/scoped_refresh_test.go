package distributedlock_test

import (
	"context"
	"errors"
	"testing"
	"testing/synctest"
	"time"

	"github.com/primandproper/primitives-go/v3/distributedlock"
	distributedlockmock "github.com/primandproper/primitives-go/v3/distributedlock/mock"

	"github.com/shoenig/test"
	"github.com/shoenig/test/must"
)

const refreshTTL = 3 * time.Second

// newRefreshFixture wraps one mock lock, whose Refresh is the test's to script,
// in an auto-refreshing adapter.
func newRefreshFixture(t *testing.T, refresh func(ctx context.Context) error) (*distributedlock.PollingScopedLocker, *distributedlockmock.LockMock) {
	t.Helper()

	held := &distributedlockmock.LockMock{
		TokenFunc:   func() uint64 { return 42 },
		RefreshFunc: func(ctx context.Context, _ time.Duration) error { return refresh(ctx) },
		ReleaseFunc: func(context.Context) error { return nil },
	}

	scoped, err := distributedlock.NewScopedLocker(
		&distributedlockmock.LockerMock{
			AcquireFunc: func(context.Context, string, time.Duration) (distributedlock.Lock, error) {
				return held, nil
			},
		},
		distributedlock.WithScopedLockTTL(refreshTTL),
		distributedlock.WithAutoRefresh(),
	)
	must.NoError(t, err)

	return scoped, held
}

func TestTokenFromContext(T *testing.T) {
	T.Parallel()

	T.Run("absent", func(t *testing.T) {
		t.Parallel()

		token, ok := distributedlock.TokenFromContext(t.Context())
		test.False(t, ok)
		test.EqOp(t, uint64(0), token)
	})

	T.Run("the innermost lock's token wins", func(t *testing.T) {
		t.Parallel()

		ctx := distributedlock.ContextWithToken(distributedlock.ContextWithToken(t.Context(), 9), 4)
		token, ok := distributedlock.TokenFromContext(ctx)
		test.True(t, ok)
		test.EqOp(t, uint64(4), token)
	})

	T.Run("fn sees the token of the lock that is held", func(t *testing.T) {
		t.Parallel()

		scoped, _ := newRefreshFixture(t, func(context.Context) error { return nil })
		must.NoError(t, scoped.WithLock(t.Context(), scopedTestKey, func(ctx context.Context) error {
			token, ok := distributedlock.TokenFromContext(ctx)
			test.True(t, ok)
			test.EqOp(t, uint64(42), token)

			return nil
		}))
	})
}

func TestScopedLocker_WithAutoRefresh(T *testing.T) {
	T.Parallel()

	T.Run("rejects a TTL with no interval in it", func(t *testing.T) {
		t.Parallel()

		for _, ttl := range []time.Duration{-time.Second, 0, 2} {
			_, err := distributedlock.NewScopedLocker(&distributedlockmock.LockerMock{},
				distributedlock.WithScopedLockTTL(ttl), distributedlock.WithAutoRefresh())
			test.ErrorIs(t, err, distributedlock.ErrInvalidTTL)
		}
	})

	T.Run("refreshes at a third of the TTL and stops with fn", func(t *testing.T) {
		t.Parallel()

		synctest.Test(t, func(t *testing.T) {
			start := time.Now()
			var at []time.Duration
			scoped, held := newRefreshFixture(t, func(context.Context) error {
				at = append(at, time.Since(start))

				return nil
			})

			must.NoError(t, scoped.WithLock(t.Context(), scopedTestKey, func(ctx context.Context) error {
				time.Sleep(refreshTTL + refreshTTL/6)

				return ctx.Err()
			}))
			time.Sleep(refreshTTL)

			test.Eq(t, []time.Duration{time.Second, 2 * time.Second, 3 * time.Second}, at)
			for _, call := range held.RefreshCalls() {
				test.EqOp(t, refreshTTL, call.TTL)
			}
			test.SliceLen(t, 1, held.ReleaseCalls())
		})
	})

	T.Run("does not refresh unless asked", func(t *testing.T) {
		t.Parallel()

		synctest.Test(t, func(t *testing.T) {
			scoped, raw := newScopedFixture(t)

			// The memory locker enforces its TTL, so an unrefreshed lock is free
			// again once that has passed.
			err := scoped.WithLock(t.Context(), scopedTestKey, func(ctx context.Context) error {
				time.Sleep(2 * scopedLockTTL)
				_, acquireErr := raw.Acquire(ctx, scopedTestKey, scopedLockTTL)
				test.NoError(t, acquireErr)

				return ctx.Err()
			})
			test.ErrorIs(t, err, distributedlock.ErrLockNotHeld)
			test.False(t, errors.Is(err, distributedlock.ErrLockLost))
		})
	})

	T.Run("a lock reported lost cancels fn at once", func(t *testing.T) {
		t.Parallel()

		synctest.Test(t, func(t *testing.T) {
			scoped, _ := newRefreshFixture(t, func(context.Context) error { return distributedlock.ErrLockNotHeld })

			start := time.Now()
			acquired, err := scoped.TryWithLock(t.Context(), scopedTestKey, func(ctx context.Context) error {
				<-ctx.Done()
				test.EqOp(t, refreshTTL/3, time.Since(start))
				test.ErrorIs(t, ctx.Err(), context.Canceled)
				test.ErrorIs(t, context.Cause(ctx), distributedlock.ErrLockLost)
				test.ErrorIs(t, context.Cause(ctx), distributedlock.ErrLockNotHeld)

				return ctx.Err()
			})
			test.True(t, acquired)
			// The caller can tell this from a cancellation of its own.
			test.ErrorIs(t, err, distributedlock.ErrLockLost)
			test.ErrorIs(t, err, context.Canceled)
		})
	})

	T.Run("a refresh that fails and then recovers keeps the lock", func(t *testing.T) {
		t.Parallel()

		synctest.Test(t, func(t *testing.T) {
			var calls int
			scoped, _ := newRefreshFixture(t, func(context.Context) error {
				calls++
				if calls%2 != 0 {
					return errors.New("connection reset")
				}

				return nil
			})

			must.NoError(t, scoped.WithLock(t.Context(), scopedTestKey, func(ctx context.Context) error {
				time.Sleep(3 * refreshTTL)

				return ctx.Err()
			}))
		})
	})

	T.Run("a full TTL without a successful refresh is a loss", func(t *testing.T) {
		t.Parallel()

		errUnreachable := errors.New("connection refused")

		for name, refresh := range map[string]func(context.Context) error{
			"failing": func(context.Context) error { return errUnreachable },
			"hanging": func(ctx context.Context) error {
				<-ctx.Done()

				return errUnreachable
			},
			"panicking": func(context.Context) error { panic("refresh bug") },
		} {
			t.Run(name, func(t *testing.T) {
				t.Parallel()

				synctest.Test(t, func(t *testing.T) {
					scoped, _ := newRefreshFixture(t, refresh)

					start := time.Now()
					err := scoped.WithLock(t.Context(), scopedTestKey, func(ctx context.Context) error {
						<-ctx.Done()
						test.EqOp(t, refreshTTL, time.Since(start))
						test.ErrorIs(t, context.Cause(ctx), distributedlock.ErrLockLost)

						return nil
					})
					test.ErrorIs(t, err, distributedlock.ErrLockLost)
					if name != "panicking" {
						test.ErrorIs(t, err, errUnreachable)
					}
				})
			})
		}
	})

	T.Run("keeps refreshing after the caller's context is canceled", func(t *testing.T) {
		t.Parallel()

		synctest.Test(t, func(t *testing.T) {
			scoped, held := newRefreshFixture(t, func(ctx context.Context) error { return ctx.Err() })

			ctx, cancel := context.WithCancel(t.Context())
			err := scoped.WithLock(ctx, scopedTestKey, func(ctx context.Context) error {
				cancel()
				<-ctx.Done()
				test.False(t, errors.Is(context.Cause(ctx), distributedlock.ErrLockLost))
				time.Sleep(2 * refreshTTL)

				return ctx.Err()
			})
			test.ErrorIs(t, err, context.Canceled)
			test.False(t, errors.Is(err, distributedlock.ErrLockLost))
			test.True(t, len(held.RefreshCalls()) >= 5)
		})
	})

	T.Run("fn returning mid-refresh waits for it, uninterrupted, before releasing", func(t *testing.T) {
		t.Parallel()

		synctest.Test(t, func(t *testing.T) {
			var refreshed bool
			scoped, held := newRefreshFixture(t, func(ctx context.Context) error {
				time.Sleep(refreshTTL / 6)
				refreshed = true

				return ctx.Err()
			})
			held.ReleaseFunc = func(context.Context) error {
				test.True(t, refreshed)

				return nil
			}

			must.NoError(t, scoped.WithLock(t.Context(), scopedTestKey, func(context.Context) error {
				time.Sleep(refreshTTL/3 + time.Millisecond)

				return nil
			}))
			test.SliceLen(t, 1, held.ReleaseCalls())
		})
	})

	T.Run("a panicking fn stops the watchdog and releases the lock", func(t *testing.T) {
		t.Parallel()

		synctest.Test(t, func(t *testing.T) {
			scoped, held := newRefreshFixture(t, func(context.Context) error { return nil })

			func() {
				defer func() { test.Eq(t, any("boom"), recover()) }()
				_ = scoped.WithLock(t.Context(), scopedTestKey, func(context.Context) error { panic("boom") })
			}()

			// synctest fails the test if the watchdog is still running.
			test.SliceLen(t, 1, held.ReleaseCalls())
		})
	})
}
