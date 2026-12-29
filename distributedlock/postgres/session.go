package postgres

import (
	"context"
	"database/sql"
	"database/sql/driver"
	stderrors "errors"
	"time"

	"github.com/primandproper/primitives-go/v3/distributedlock"
	platformerrors "github.com/primandproper/primitives-go/v3/errors"
	"github.com/primandproper/primitives-go/v3/observability"
)

// statementTimeout bounds each statement on the lock session. The statements run
// on contexts detached from their callers', so this is the only bound they have.
// None of them waits for a lock, so one that takes this long is on a connection
// that has stopped answering, and pgx closes it when the deadline passes.
const statementTimeout = 5 * time.Second

// session is the one connection all of a Locker's locks live on. It exists while
// the Locker holds a lock, and goes back to the pool with the last of them.
type session struct {
	conn *sql.Conn
	// owed are the locks this session may still hold that no handle stands for:
	// an unlock that failed, or an acquisition whose answer never arrived. They
	// are unlocked at the next opportunity, and until then the connection must not
	// be returned to the pool.
	owed map[int64]struct{}
	// suspect records that postgres disagreed about which locks the session holds.
	// The connection is then closed rather than returned to the pool.
	suspect bool
}

// enter waits for the caller's turn on the session. Every successful enter is
// paired with a leave.
func (l *Locker) enter(ctx context.Context) error {
	// Checked first because select picks at random between two ready cases.
	if err := ctx.Err(); err != nil {
		return err
	}

	select {
	case l.turn <- struct{}{}:
		return nil
	case <-ctx.Done():
		return ctx.Err()
	}
}

// leave retries any unlock still owed, gives the connection up if no lock needs it
// any longer, and ends the caller's turn.
func (l *Locker) leave(ctx context.Context) {
	defer func() { <-l.turn }()

	l.settle(ctx)

	s := l.session
	if s == nil || len(l.outstanding) > 0 {
		return
	}

	l.setSession(nil)

	if len(s.owed) > 0 || s.suspect {
		// Closing the connection ends the session, which frees whatever it still holds.
		if err := discardConn(s.conn); err != nil {
			observability.AcknowledgeError(err, l.o11y.Logger(), nil, "discarding postgres lock session")
		}
		return
	}

	if err := s.conn.Close(); err != nil && !stderrors.Is(err, sql.ErrConnDone) {
		observability.AcknowledgeError(err, l.o11y.Logger(), nil, "returning postgres conn to pool")
	}
}

// withConnWait bounds ctx by the configured connection wait, if there is one, less
// the part of it already spent.
func (l *Locker) withConnWait(ctx context.Context, spent time.Duration) (context.Context, context.CancelFunc) {
	if l.connWaitTimeout > 0 {
		return context.WithTimeout(ctx, l.connWaitTimeout-spent)
	}

	return ctx, func() {}
}

// connWaitErr translates a failed wait for a connection. If our own bound fired
// while the caller's context is still live, the wait is reported as contention.
func (l *Locker) connWaitErr(ctx context.Context, err error) error {
	if l.connWaitTimeout > 0 && stderrors.Is(err, context.DeadlineExceeded) && ctx.Err() == nil {
		return distributedlock.ErrLockNotAcquired
	}

	return platformerrors.Wrap(err, "reserving postgres conn")
}

// connect reserves a connection for a new session. waited is how much of the
// connection wait the caller spent getting the turn, which it has. There is no
// current session.
func (l *Locker) connect(ctx context.Context, waited time.Duration) error {
	waitCtx, cancel := l.withConnWait(ctx, waited)
	defer cancel()

	conn, err := l.writeDB.Conn(waitCtx)
	if err != nil {
		return l.connWaitErr(ctx, err)
	}

	l.setSession(&session{conn: conn, owed: make(map[int64]struct{})})

	return nil
}

// tryLock takes lockID on the session, connecting first if there is none, and
// returns the fencing token. The caller has the turn, and waited is how long it
// waited for it. The time statements take is not passed on to connect: a stalled
// one would leave no wait for the connection that replaces it, and the failure
// would look like contention.
//
// A session that turns out to be dead is replaced once: the locks it held are
// already gone, and this acquisition does not depend on them.
func (l *Locker) tryLock(ctx context.Context, waited time.Duration, lockID int64) (uint64, error) {
	for {
		reused := l.session != nil
		if !reused {
			if err := l.connect(ctx, waited); err != nil {
				return 0, err
			}
		}

		// Postgres grants a session a lock it already holds, so a lock this
		// session has must be refused here. The session is checked first, because
		// if it has died then so has the lock.
		_, held := l.outstanding[lockID]
		_, owed := l.session.owed[lockID]
		if held || owed {
			if l.alive(ctx) {
				return 0, distributedlock.ErrLockNotAcquired
			}
			continue
		}

		var fence sql.Null[uint64]
		err := l.queryRow(ctx, &fence, queryAcquireSession, lockID)
		if err == nil {
			if !fence.Valid {
				return 0, distributedlock.ErrLockNotAcquired
			}
			return fence.V, nil
		}

		// The lock may have been granted before the statement failed, and a session
		// lock survives its statement's rollback.
		l.session.owed[lockID] = struct{}{}

		// A statement that timed out is not repeated: the caller has waited enough.
		if l.alive(ctx) || !reused || stderrors.Is(err, context.DeadlineExceeded) {
			return 0, platformerrors.Wrap(err, "calling pg_try_advisory_lock")
		}
	}
}

// unlock frees h's lock and forgets h. lost reports that the unlock failed because
// the session had died, taking every lock with it. After any other failure the
// lock is still owed an unlock. The caller has the turn, and h is held.
func (l *Locker) unlock(ctx context.Context, h *lock) (lost bool, err error) {
	l.mu.Lock()
	delete(l.outstanding, h.lockID)
	l.mu.Unlock()

	err = l.queryUnlock(ctx, h.lockID)
	if err == nil {
		return false, nil
	}

	if isUnlockNotHeld(err) {
		// We believed we held it, so this is a real inconsistency. Surface it rather
		// than reporting a clean release.
		l.session.suspect = true
		return false, err
	}

	l.session.owed[h.lockID] = struct{}{}

	return !l.alive(ctx), err
}

// settle retries the unlocks the session owes. The caller has the turn.
func (l *Locker) settle(ctx context.Context) {
	// With no handles left, leave closes the connection, which settles everything.
	if l.session == nil || len(l.outstanding) == 0 {
		return
	}

	for lockID := range l.session.owed {
		err := l.queryUnlock(ctx, lockID)
		if err == nil || isUnlockNotHeld(err) {
			// Not held is expected here: the statement that failed may have taken
			// effect, or never have been granted the lock.
			delete(l.session.owed, lockID)
			continue
		}

		observability.AcknowledgeError(err, l.o11y.Logger(), nil, "retrying postgres advisory unlock")

		if !l.alive(ctx) {
			return
		}
	}
}

// alive reports whether the session still answers, and drops it if it does not.
// The caller has the turn, and there is a session.
func (l *Locker) alive(ctx context.Context) bool {
	return l.checkAlive(ctx) == nil
}

// checkAlive is alive, returning what was wrong with the session.
func (l *Locker) checkAlive(ctx context.Context) error {
	var one int
	err := l.queryRow(ctx, &one, queryPing)
	if err != nil {
		l.dropSession(err)
	}

	return err
}

// dropSession closes the session's connection and forgets every lock on it, so
// that their handles report ErrLockNotHeld. The caller has the turn.
func (l *Locker) dropSession(cause error) {
	s := l.session

	l.mu.Lock()
	lost := len(l.outstanding)
	clear(l.outstanding)
	l.session = nil
	l.mu.Unlock()

	observability.AcknowledgeError(cause, l.o11y.Logger(), nil, "postgres lock session ended, dropping the %d locks still held on it", lost)

	if err := discardConn(s.conn); err != nil {
		observability.AcknowledgeError(err, l.o11y.Logger(), nil, "discarding postgres lock session")
	}
}

// setSession replaces the session. The caller has the turn.
func (l *Locker) setSession(s *session) {
	l.mu.Lock()
	defer l.mu.Unlock()

	l.session = s
}

// holds reports whether h is still a held lock.
func (l *Locker) holds(h *lock) bool {
	l.mu.Lock()
	defer l.mu.Unlock()

	return l.outstanding[h.lockID] == h
}

func (l *Locker) queryUnlock(ctx context.Context, lockID int64) error {
	var unlocked bool
	if err := l.queryRow(ctx, &unlocked, queryReleaseSession, lockID); err != nil {
		return platformerrors.Wrap(err, "calling pg_advisory_unlock")
	}

	if !unlocked {
		return errUnlockNotHeld
	}

	return nil
}

// queryRow runs a one-value query on the session. ctx contributes its values and
// not its cancellation: pgx closes a connection whose query is canceled, and that
// would drop every other caller's lock.
func (l *Locker) queryRow(ctx context.Context, dest any, query string, args ...any) error {
	ctx, cancel := context.WithTimeout(context.WithoutCancel(ctx), statementTimeout)
	defer cancel()

	return l.session.conn.QueryRowContext(ctx, query, args...).Scan(dest)
}

// discardConn closes conn's physical connection rather than returning it to the
// pool, which ends its session and frees every lock the session holds. A conn
// database/sql has already discarded is not an error.
func discardConn(conn *sql.Conn) error {
	err := conn.Raw(func(any) error { return driver.ErrBadConn })
	if err != nil && !stderrors.Is(err, driver.ErrBadConn) && !stderrors.Is(err, sql.ErrConnDone) {
		return err
	}

	return nil
}
