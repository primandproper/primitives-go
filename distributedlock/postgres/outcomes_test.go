package postgres

import (
	"context"
	"errors"
	"testing"
	"time"

	circuitbreakingmock "github.com/primandproper/primitives-go/v3/circuitbreaking/mock"
	"github.com/primandproper/primitives-go/v3/distributedlock"

	"github.com/DATA-DOG/go-sqlmock"
	"github.com/shoenig/test"
	"github.com/shoenig/test/must"
)

func TestLocker_ReportsOneOutcomePerCall(T *testing.T) {
	T.Parallel()

	answer := func(ok bool) *sqlmock.Rows { return sqlmock.NewRows([]string{"v"}).AddRow(ok) }

	// acquired hands back a held lock and a breaker that has already heard one
	// success for the acquisition.
	acquired := func(t *testing.T) (*lock, sqlmock.Sqlmock, *circuitbreakingmock.CircuitBreakerMock) {
		t.Helper()

		client, mock := buildSqlmockClient(t)
		t.Cleanup(func() { _ = client.Close() })
		cb, _ := newTrippableBreaker()

		mock.ExpectQuery(`pg_try_advisory_lock`).WillReturnRows(sqlmock.NewRows([]string{"v"}).AddRow("7"))
		h, err := newTestLockerWithCB(t, client, cb).Acquire(t.Context(), "k", time.Minute)
		must.NoError(t, err)
		must.SliceLen(t, 1, cb.SucceededCalls())

		return h.(*lock), mock, cb
	}

	T.Run("refresh of a lock no longer outstanding", func(t *testing.T) {
		t.Parallel()

		h, mock, cb := acquired(t)
		mock.ExpectQuery(`SELECT pg_advisory_unlock`).WillReturnRows(answer(true))
		must.NoError(t, h.Release(t.Context()))
		must.SliceLen(t, 2, cb.SucceededCalls())

		must.ErrorIs(t, h.Refresh(t.Context(), time.Minute), distributedlock.ErrLockNotHeld)
		test.SliceLen(t, 3, cb.SucceededCalls())
		test.SliceLen(t, 0, cb.FailedCalls())
	})

	for _, tc := range []struct {
		err      error
		rows     *sqlmock.Rows
		name     string
		failures int
	}{
		{name: "unlocks", rows: answer(true)},
		{name: "is told the session did not hold it", rows: answer(false)},
		{name: "is canceled", err: context.Canceled},
		{name: "cannot reach postgres", err: errors.New("connection reset"), failures: 1},
	} {
		expect := func(mock sqlmock.Sqlmock) {
			q := mock.ExpectQuery(`SELECT pg_advisory_unlock`)
			if tc.err != nil {
				q.WillReturnError(tc.err)
			} else {
				q.WillReturnRows(tc.rows)
			}
		}

		T.Run("refresh of an expired lock that "+tc.name, func(t *testing.T) {
			t.Parallel()

			h, mock, cb := acquired(t)
			expect(mock)
			h.expiresAt = time.Now().Add(-time.Second)

			must.ErrorIs(t, h.Refresh(t.Context(), time.Minute), distributedlock.ErrLockNotHeld)
			test.SliceLen(t, tc.failures, cb.FailedCalls())
			test.SliceLen(t, 2-tc.failures, cb.SucceededCalls())
		})
	}

	T.Run("caller cancellation is never a failure", func(t *testing.T) {
		t.Parallel()

		client, _ := buildSqlmockClient(t)
		t.Cleanup(func() { _ = client.Close() })
		cb, _ := newTrippableBreaker()
		l := newTestLockerWithCB(t, client, cb)

		ctx, cancel := context.WithCancel(t.Context())
		cancel()

		for range 5 {
			_, err := l.Acquire(ctx, "k", time.Minute)
			must.ErrorIs(t, err, context.Canceled)
		}

		test.SliceLen(t, 0, cb.FailedCalls())
		test.SliceLen(t, 5, cb.SucceededCalls())
	})
}

func TestScopedLocker_CallerCancellationIsNotAFailure(T *testing.T) {
	T.Parallel()

	for name, call := range map[string]func(context.Context, *ScopedLocker) error{
		"WithLock": func(ctx context.Context, s *ScopedLocker) error {
			return s.WithLock(ctx, "k", func(context.Context) error { return nil })
		},
		"TryWithLock": func(ctx context.Context, s *ScopedLocker) error {
			_, err := s.TryWithLock(ctx, "k", func(context.Context) error { return nil })
			return err
		},
	} {
		T.Run(name, func(t *testing.T) {
			t.Parallel()

			client, _ := buildSqlmockClient(t)
			t.Cleanup(func() { _ = client.Close() })
			cb, _ := newTrippableBreaker()

			s, err := NewPostgresScopedLocker(&Config{}, client, cb)
			must.NoError(t, err)

			ctx, cancel := context.WithCancel(t.Context())
			cancel()

			must.ErrorIs(t, call(ctx, s), context.Canceled)
			test.SliceLen(t, 0, cb.FailedCalls())
			test.SliceLen(t, 1, cb.SucceededCalls())
		})
	}
}
