package postgres

import (
	"context"
	"errors"
	"fmt"
	"testing"
	"testing/synctest"
	"time"

	cbnoop "github.com/primandproper/primitives-go/v3/circuitbreaking/noop"
	"github.com/primandproper/primitives-go/v3/config"
	"github.com/primandproper/primitives-go/v3/distributedlock"
	"github.com/primandproper/primitives-go/v3/testutils/containers/pgtest"

	"github.com/DATA-DOG/go-sqlmock"
	"github.com/shoenig/test"
	"github.com/shoenig/test/must"
)

func expectAcquire(mock sqlmock.Sqlmock, key string) *sqlmock.ExpectedQuery {
	return mock.ExpectQuery(`pg_try_advisory_lock`).
		WithArgs(hashLockID(0, key)).
		WillReturnRows(sqlmock.NewRows([]string{"v"}).AddRow("7"))
}

func expectUnlock(mock sqlmock.Sqlmock, key string) *sqlmock.ExpectedQuery {
	return mock.ExpectQuery(`SELECT pg_advisory_unlock`).
		WithArgs(hashLockID(0, key)).
		WillReturnRows(sqlmock.NewRows([]string{"v"}).AddRow(true))
}

func expectPing(mock sqlmock.Sqlmock) *sqlmock.ExpectedQuery {
	return mock.ExpectQuery(`SELECT 1`).WillReturnRows(sqlmock.NewRows([]string{"v"}).AddRow(1))
}

func mustAcquire(t *testing.T, l distributedlock.Locker, key string) distributedlock.Lock {
	t.Helper()

	h, err := l.Acquire(t.Context(), key, time.Minute)
	must.NoError(t, err)

	return h
}

func TestLocker_Session_Unit(T *testing.T) {
	T.Parallel()

	T.Run("refuses a key it already holds", func(t *testing.T) {
		t.Parallel()
		client, mock := buildSqlmockClient(t)
		t.Cleanup(func() { _ = client.Close() })
		l := newTestLocker(t, client)

		expectAcquire(mock, "k")
		expectPing(mock)
		expectUnlock(mock, "k")

		h := mustAcquire(t, l, "k")
		_, err := l.Acquire(t.Context(), "k", time.Minute)
		must.ErrorIs(t, err, distributedlock.ErrLockNotAcquired)
		must.NoError(t, h.Release(t.Context()))
		must.NoError(t, mock.ExpectationsWereMet())
	})

	T.Run("a failed unlock keeps the other locks and is retried", func(t *testing.T) {
		t.Parallel()
		client, mock := buildSqlmockClient(t)
		t.Cleanup(func() { _ = client.Close() })
		l := newTestLocker(t, client)

		expectAcquire(mock, "a")
		expectAcquire(mock, "b")
		// The release fails, and so does its immediate retry.
		for range 2 {
			expectUnlock(mock, "a").WillReturnError(errors.New("unlock boom"))
			expectPing(mock)
		}
		// Until the unlock succeeds, the session would be granted "a" again.
		expectPing(mock)
		expectUnlock(mock, "a")
		expectAcquire(mock, "a")
		expectPing(mock)

		a, b := mustAcquire(t, l, "a"), mustAcquire(t, l, "b")

		err := a.Release(t.Context())
		must.Error(t, err)
		must.False(t, errors.Is(err, distributedlock.ErrLockNotHeld))

		_, err = l.Acquire(t.Context(), "a", time.Minute)
		must.ErrorIs(t, err, distributedlock.ErrLockNotAcquired)
		mustAcquire(t, l, "a")

		must.NoError(t, b.Refresh(t.Context(), time.Minute))
		must.NoError(t, mock.ExpectationsWereMet())
	})

	T.Run("a lock still owed an unlock closes the connection with the last handle", func(t *testing.T) {
		t.Parallel()
		client, mock := buildSqlmockClient(t)
		t.Cleanup(func() { _ = client.Close() })
		l := newTestLocker(t, client)

		expectAcquire(mock, "k")
		expectUnlock(mock, "k").WillReturnError(errors.New("unlock boom"))
		expectPing(mock)

		must.Error(t, mustAcquire(t, l, "k").Release(t.Context()))
		test.EqOp(t, 0, client.db.Stats().OpenConnections)
		must.NoError(t, mock.ExpectationsWereMet())
	})

	T.Run("a failed acquisition keeps the other locks and is undone", func(t *testing.T) {
		t.Parallel()
		client, mock := buildSqlmockClient(t)
		t.Cleanup(func() { _ = client.Close() })
		l := newTestLocker(t, client)

		expectAcquire(mock, "a")
		expectAcquire(mock, "b").WillReturnError(errors.New("acquire boom"))
		expectPing(mock)
		expectUnlock(mock, "b")
		expectPing(mock)

		a := mustAcquire(t, l, "a")
		_, err := l.Acquire(t.Context(), "b", time.Minute)
		must.Error(t, err)
		must.NoError(t, a.Refresh(t.Context(), time.Minute))
		must.NoError(t, mock.ExpectationsWereMet())
	})

	T.Run("an unlock the session disowns closes the connection rather than pooling it", func(t *testing.T) {
		t.Parallel()
		client, mock := buildSqlmockClient(t)
		t.Cleanup(func() { _ = client.Close() })
		l := newTestLocker(t, client)

		expectAcquire(mock, "k")
		expectUnlock(mock, "k").WillReturnRows(sqlmock.NewRows([]string{"v"}).AddRow(false))

		must.ErrorIs(t, mustAcquire(t, l, "k").Release(t.Context()), errUnlockNotHeld)
		test.EqOp(t, 0, client.db.Stats().OpenConnections)
	})

	T.Run("waiting for a turn honors the caller and the connection wait", func(t *testing.T) {
		t.Parallel()
		client, mock := buildSqlmockClient(t)
		t.Cleanup(func() { _ = client.Close() })
		l, err := NewPostgresLocker(&Config{ConnWaitTimeout: config.Duration(20 * time.Millisecond)}, client, cbnoop.NewCircuitBreaker())
		must.NoError(t, err)

		expectAcquire(mock, "k")
		expectPing(mock)
		h := mustAcquire(t, l, "k")

		must.NoError(t, l.enter(t.Context()))

		_, err = l.Acquire(t.Context(), "other", time.Minute)
		must.ErrorIs(t, err, distributedlock.ErrLockNotAcquired)

		ctx, cancel := context.WithTimeout(t.Context(), 20*time.Millisecond)
		defer cancel()

		// The lock is still held, so giving up must not claim otherwise.
		err = h.Refresh(ctx, time.Minute)
		must.ErrorIs(t, err, context.DeadlineExceeded)
		must.False(t, errors.Is(err, distributedlock.ErrLockNotHeld))

		l.leave(t.Context())
		must.NoError(t, h.Refresh(t.Context(), time.Minute))
	})

	T.Run("both waits for a connection share one bound", func(t *testing.T) {
		t.Parallel()
		synctest.Test(t, func(t *testing.T) {
			client, _ := buildSqlmockClient(t)
			defer func() { _ = client.Close() }()
			client.db.SetMaxOpenConns(1)
			l, err := NewPostgresLocker(&Config{ConnWaitTimeout: config.Duration(5 * time.Second)}, client, cbnoop.NewCircuitBreaker())
			must.NoError(t, err)

			busy, err := client.db.Conn(t.Context())
			must.NoError(t, err)
			defer func() { _ = busy.Close() }()

			must.NoError(t, l.enter(t.Context()))
			time.AfterFunc(3*time.Second, func() { l.leave(t.Context()) })

			start := time.Now()
			_, err = l.Acquire(t.Context(), "k", time.Minute)
			must.ErrorIs(t, err, distributedlock.ErrLockNotAcquired)
			test.EqOp(t, 5*time.Second, time.Since(start))
		})
	})

	T.Run("a stalled statement does not use up the wait for a new connection", func(t *testing.T) {
		t.Parallel()
		synctest.Test(t, func(t *testing.T) {
			client, mock := buildSqlmockClient(t)
			defer func() { _ = client.Close() }()
			l := newTestLocker(t, client)

			// sqlmock refuses to reconnect once its last connection has closed.
			spare, err := client.db.Conn(t.Context())
			must.NoError(t, err)
			defer func() { _ = spare.Close() }()

			expectAcquire(mock, "k")
			expectPing(mock).WillDelayFor(time.Hour)
			expectAcquire(mock, "k")

			mustAcquire(t, l, "k")

			start := time.Now()
			mustAcquire(t, l, "k")
			test.EqOp(t, statementTimeout, time.Since(start))
			must.NoError(t, mock.ExpectationsWereMet())
		})
	})

	T.Run("a stalled check after a failed statement does not use up the wait either", func(t *testing.T) {
		t.Parallel()
		synctest.Test(t, func(t *testing.T) {
			client, mock := buildSqlmockClient(t)
			defer func() { _ = client.Close() }()
			l := newTestLocker(t, client)

			// sqlmock refuses to reconnect once its last connection has closed.
			spare, err := client.db.Conn(t.Context())
			must.NoError(t, err)
			defer func() { _ = spare.Close() }()

			expectAcquire(mock, "held")
			expectAcquire(mock, "k").WillReturnError(errors.New("connection reset"))
			expectPing(mock).WillDelayFor(time.Hour)
			expectAcquire(mock, "k")

			mustAcquire(t, l, "held")

			start := time.Now()
			mustAcquire(t, l, "k")
			test.EqOp(t, statementTimeout, time.Since(start))
			must.NoError(t, mock.ExpectationsWereMet())
		})
	})

	T.Run("time spent waiting for a turn still counts after a stalled statement", func(t *testing.T) {
		t.Parallel()
		synctest.Test(t, func(t *testing.T) {
			client, mock := buildSqlmockClient(t)
			defer func() { _ = client.Close() }()
			l, err := NewPostgresLocker(&Config{}, client, cbnoop.NewCircuitBreaker())
			must.NoError(t, err)

			expectAcquire(mock, "k")
			expectPing(mock).WillDelayFor(time.Hour)

			mustAcquire(t, l, "k")

			// The pool has no room for a replacement once the locker's connection dies.
			busy, err := client.db.Conn(t.Context())
			must.NoError(t, err)
			defer func() { _ = busy.Close() }()
			client.db.SetMaxOpenConns(1)

			must.NoError(t, l.enter(t.Context()))
			time.AfterFunc(3*time.Second, func() { l.leave(t.Context()) })

			start := time.Now()
			_, err = l.Acquire(t.Context(), "k", time.Minute)
			must.ErrorIs(t, err, distributedlock.ErrLockNotAcquired)
			test.EqOp(t, DefaultConnWaitTimeout+statementTimeout, time.Since(start))
		})
	})

	T.Run("a refresh returns when its context ends, and the lock is kept", func(t *testing.T) {
		t.Parallel()
		synctest.Test(t, func(t *testing.T) {
			client, mock := buildSqlmockClient(t)
			defer func() { _ = client.Close() }()
			l := newTestLocker(t, client)

			expectAcquire(mock, "k")
			expectPing(mock).WillDelayFor(4 * time.Second)
			expectPing(mock)
			expectUnlock(mock, "k")

			h := mustAcquire(t, l, "k")

			ctx, cancel := context.WithTimeout(t.Context(), time.Second)
			defer cancel()

			start := time.Now()
			err := h.Refresh(ctx, time.Minute)
			must.ErrorIs(t, err, context.DeadlineExceeded)
			must.False(t, errors.Is(err, distributedlock.ErrLockNotHeld))
			test.EqOp(t, time.Second, time.Since(start))

			// The abandoned check keeps its turn, so this one waits for it.
			must.NoError(t, h.Refresh(t.Context(), time.Minute))
			test.EqOp(t, 4*time.Second, time.Since(start))
			must.NoError(t, h.Release(t.Context()))
			must.NoError(t, mock.ExpectationsWereMet())
		})
	})

	T.Run("an abandoned refresh that finds the session dead drops the lock", func(t *testing.T) {
		t.Parallel()
		synctest.Test(t, func(t *testing.T) {
			client, mock := buildSqlmockClient(t)
			defer func() { _ = client.Close() }()
			l := newTestLocker(t, client)

			expectAcquire(mock, "k")
			expectPing(mock).WillDelayFor(time.Hour)

			h := mustAcquire(t, l, "k")

			ctx, cancel := context.WithTimeout(t.Context(), time.Second)
			defer cancel()

			must.ErrorIs(t, h.Refresh(ctx, time.Minute), context.DeadlineExceeded)
			must.ErrorIs(t, h.Refresh(t.Context(), time.Minute), distributedlock.ErrLockNotHeld)
			test.EqOp(t, 0, client.db.Stats().OpenConnections)
		})
	})
}

func TestLocker_Session_Container(T *testing.T) {
	T.Parallel()

	pgtest.Run(T, func(_ context.Context, pg *pgtest.Instance) {
		// Each subtest has a pool of its own, so that its counts are its own too.
		newClient := func(t *testing.T) *testDBClient {
			t.Helper()

			return &testDBClient{db: pg.Schema(t, pgtest.WithPoolSize(4, 4)).DB}
		}

		// kill ends the backend l's locks are on.
		kill := func(t *testing.T, l distributedlock.Locker) {
			t.Helper()

			var pid int
			must.NoError(t, l.(*Locker).session.conn.QueryRowContext(t.Context(), "SELECT pg_backend_pid()").Scan(&pid))

			var ended bool
			must.NoError(t, pg.DB.QueryRowContext(t.Context(), "SELECT pg_terminate_backend($1, 5000)", pid).Scan(&ended))
			must.True(t, ended)
		}

		T.Run("fifty locks use one connection", func(t *testing.T) {
			t.Parallel()
			client := newClient(t)
			l, other := newTestLocker(t, client), newTestLocker(t, client)
			t.Cleanup(func() { _ = l.Close(); _ = other.Close() })

			held := make([]distributedlock.Lock, 50)
			for i := range held {
				held[i] = mustAcquire(t, l, fmt.Sprintf("fifty_%d", i))
			}
			test.EqOp(t, 1, client.db.Stats().InUse)

			for _, h := range held {
				_, err := l.Acquire(t.Context(), h.Key(), time.Minute)
				must.ErrorIs(t, err, distributedlock.ErrLockNotAcquired)
				_, err = other.Acquire(t.Context(), h.Key(), time.Minute)
				must.ErrorIs(t, err, distributedlock.ErrLockNotAcquired)
			}

			for _, h := range held {
				must.NoError(t, h.Release(t.Context()))
			}
			test.EqOp(t, 0, client.db.Stats().InUse)

			mustAcquire(t, other, held[0].Key())
		})

		T.Run("killing the session loses every lock and the next Acquire reconnects", func(t *testing.T) {
			t.Parallel()
			l := newTestLocker(t, newClient(t))
			t.Cleanup(func() { _ = l.Close() })

			a, b, c := mustAcquire(t, l, "kill_a"), mustAcquire(t, l, "kill_b"), mustAcquire(t, l, "kill_c")
			kill(t, l)

			test.ErrorIs(t, a.Release(t.Context()), distributedlock.ErrLockNotHeld)
			test.ErrorIs(t, b.Refresh(t.Context(), time.Minute), distributedlock.ErrLockNotHeld)

			again := mustAcquire(t, l, "kill_c")
			// The old handle must not release the new holder's lock.
			test.ErrorIs(t, c.Release(t.Context()), distributedlock.ErrLockNotHeld)
			test.NoError(t, again.Refresh(t.Context(), time.Minute))
		})

		T.Run("an Acquire that finds the session dead reconnects", func(t *testing.T) {
			t.Parallel()
			l := newTestLocker(t, newClient(t))
			t.Cleanup(func() { _ = l.Close() })

			// Once for a key the dead session held, and once for one it did not.
			for _, key := range []string{"dead_a", "dead_b"} {
				old := mustAcquire(t, l, "dead_a")
				kill(t, l)

				next := mustAcquire(t, l, key)
				test.ErrorIs(t, old.Refresh(t.Context(), time.Minute), distributedlock.ErrLockNotHeld)
				must.NoError(t, next.Release(t.Context()))
			}
		})

		T.Run("canceling one caller does not release another's lock", func(t *testing.T) {
			t.Parallel()
			client := newClient(t)
			l, other := newTestLocker(t, client), newTestLocker(t, client)
			t.Cleanup(func() { _ = l.Close(); _ = other.Close() })

			held := mustAcquire(t, l, "cancel_held")

			// The deadlines are spread so that some pass while a statement is running.
			for i := range 200 {
				ctx, cancel := context.WithTimeout(t.Context(), time.Duration(i)*10*time.Microsecond)
				if h, err := l.Acquire(ctx, "cancel_other", time.Minute); err == nil {
					_ = h.Refresh(ctx, time.Minute)
					must.NoError(t, h.Release(ctx))
				}
				cancel()
			}

			_, err := other.Acquire(t.Context(), "cancel_held", time.Minute)
			must.ErrorIs(t, err, distributedlock.ErrLockNotAcquired)
			must.NoError(t, held.Refresh(t.Context(), time.Minute))
			must.NoError(t, held.Release(t.Context()))
		})

		T.Run("concurrent callers share the session", func(t *testing.T) {
			t.Parallel()
			client := newClient(t)
			l := newTestLocker(t, client)
			t.Cleanup(func() { _ = l.Close() })

			errs := make(chan error)
			for i := range 16 {
				go func() {
					errs <- func() error {
						for range 10 {
							h, err := l.Acquire(t.Context(), fmt.Sprintf("concurrent_%d", i), time.Minute)
							if err != nil {
								return err
							}
							if err = h.Refresh(t.Context(), time.Minute); err != nil {
								return err
							}
							if err = h.Release(t.Context()); err != nil {
								return err
							}
						}
						return nil
					}()
				}()
			}
			for range 16 {
				test.NoError(t, <-errs)
			}
			test.EqOp(t, 0, client.db.Stats().InUse)
		})
	})
}
