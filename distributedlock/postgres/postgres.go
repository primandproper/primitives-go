package postgres

import (
	"context"
	"database/sql"
	"database/sql/driver"
	"encoding/binary"
	stderrors "errors"
	"fmt"
	"hash/fnv"
	"sync"
	"time"

	"github.com/primandproper/primitives-go/v3/circuitbreaking"
	circuitbreakingcfg "github.com/primandproper/primitives-go/v3/circuitbreaking/config"
	"github.com/primandproper/primitives-go/v3/database"
	"github.com/primandproper/primitives-go/v3/distributedlock"
	platformerrors "github.com/primandproper/primitives-go/v3/errors"
	"github.com/primandproper/primitives-go/v3/identifiers"
	"github.com/primandproper/primitives-go/v3/internal/teardown"
	"github.com/primandproper/primitives-go/v3/observability"
	"github.com/primandproper/primitives-go/v3/observability/keys"
	"github.com/primandproper/primitives-go/v3/observability/metrics"
)

const serviceName = "postgres_distributed_lock"

var (
	_ distributedlock.Locker = (*Locker)(nil)
	_ distributedlock.Lock   = (*lock)(nil)
)

// errUnlockNotHeld is pg_advisory_unlock answering that this session did not hold
// the lock it was asked to release.
var errUnlockNotHeld = platformerrors.New("pg_advisory_unlock reported the lock was not held by this session")

// isUnlockNotHeld accepts, for circuitbreaking.Report, the unlock failure that
// proves postgres answered.
func isUnlockNotHeld(err error) bool {
	return stderrors.Is(err, errUnlockNotHeld)
}

type Locker struct {
	o11y            observability.Observer
	circuitBreaker  circuitbreaking.CircuitBreaker
	acquireCounter  metrics.Int64Counter
	releaseCounter  metrics.Int64Counter
	refreshCounter  metrics.Int64Counter
	contendCounter  metrics.Int64Counter
	errCounter      metrics.Int64Counter
	latencyHist     metrics.Float64Histogram
	readDB          *sql.DB
	writeDB         *sql.DB
	outstanding     map[string]*lock
	closing         teardown.Once
	connWaitTimeout time.Duration
	mu              sync.Mutex
	namespace       int32
}

// NewPostgresLocker constructs a new postgres-backed distributedlock.Locker.
func NewPostgresLocker(
	cfg *Config,
	db database.Client,
	cb circuitbreaking.CircuitBreaker,
	opts ...Option,
) (*Locker, error) {
	if cfg == nil {
		return nil, distributedlock.ErrNilConfig
	}
	if db == nil {
		return nil, distributedlock.ErrNilDatabaseClient
	}
	// Advisory locks pin a specific session, which needs the concrete *sql.DB (Conn) —
	// available only through the RawAccess capability, not the safe Client surface.
	raw, ok := db.(database.RawAccess)
	if !ok {
		return nil, platformerrors.New("database client does not expose raw access required for advisory locks")
	}

	resolved := cfg.WithDefaults()

	o := newOptions(opts)

	mp := metrics.EnsureMetricsProvider(o.metricsProvider)

	acquireCounter, err := mp.NewInt64Counter(fmt.Sprintf("%s_acquires", serviceName))
	if err != nil {
		return nil, platformerrors.Wrap(err, "creating acquire counter")
	}
	releaseCounter, err := mp.NewInt64Counter(fmt.Sprintf("%s_releases", serviceName))
	if err != nil {
		return nil, platformerrors.Wrap(err, "creating release counter")
	}
	refreshCounter, err := mp.NewInt64Counter(fmt.Sprintf("%s_refreshes", serviceName))
	if err != nil {
		return nil, platformerrors.Wrap(err, "creating refresh counter")
	}
	contendCounter, err := mp.NewInt64Counter(fmt.Sprintf("%s_contended", serviceName))
	if err != nil {
		return nil, platformerrors.Wrap(err, "creating contention counter")
	}
	errCounter, err := mp.NewInt64Counter(fmt.Sprintf("%s_errors", serviceName))
	if err != nil {
		return nil, platformerrors.Wrap(err, "creating error counter")
	}
	latencyHist, err := mp.NewFloat64Histogram(fmt.Sprintf("%s_latency_ms", serviceName))
	if err != nil {
		return nil, platformerrors.Wrap(err, "creating latency histogram")
	}

	return &Locker{
		o11y:            observability.NewObserver(serviceName, o.logger, o.tracerProvider),
		readDB:          raw.ReadDB(),
		writeDB:         raw.WriteDB(),
		circuitBreaker:  circuitbreakingcfg.EnsureCircuitBreaker(cb, circuitbreakingcfg.WithLogger(o.logger)),
		acquireCounter:  acquireCounter,
		releaseCounter:  releaseCounter,
		refreshCounter:  refreshCounter,
		contendCounter:  contendCounter,
		errCounter:      errCounter,
		latencyHist:     latencyHist,
		namespace:       resolved.Namespace,
		outstanding:     make(map[string]*lock),
		connWaitTimeout: resolved.ConnWaitTimeout.Duration(),
	}, nil
}

// Acquire implements distributedlock.Locker.
func (l *Locker) Acquire(ctx context.Context, key string, ttl time.Duration) (distributedlock.Lock, error) {
	ctx, op := l.o11y.Begin(ctx,
		observability.WithValue(keys.LockKeyKey, key),
		observability.WithValue(keys.LockTTLKey, ttl),
	)
	defer op.End()

	if key == "" {
		return nil, distributedlock.ErrEmptyKey
	}
	if ttl <= 0 {
		return nil, distributedlock.ErrInvalidTTL
	}
	if l.circuitBreaker.CannotProceed() {
		return nil, circuitbreaking.ErrCircuitBroken
	}

	defer op.Time(ctx, nil, l.latencyHist)()

	// Each held lock pins its own write-pool connection for its entire lifetime
	// (the advisory lock lives on that session). If every connection in the write
	// pool is pinned by a held lock, Conn() would otherwise block indefinitely.
	// Bound the wait so a saturated pool surfaces as contention instead of a hang.
	connCtx := ctx
	if l.connWaitTimeout > 0 {
		var cancel context.CancelFunc
		connCtx, cancel = context.WithTimeout(ctx, l.connWaitTimeout)
		defer cancel()
	}

	conn, err := l.writeDB.Conn(connCtx)
	if err != nil {
		// If our own bounding timeout fired while the caller's context is still
		// live, the write pool is saturated by other held locks. Report that as
		// contention rather than an opaque error or an unbounded block.
		if l.connWaitTimeout > 0 && stderrors.Is(err, context.DeadlineExceeded) && ctx.Err() == nil {
			l.contendCounter.Add(ctx, 1)
			l.circuitBreaker.Succeeded()
			return nil, distributedlock.ErrLockNotAcquired
		}
		l.errCounter.Add(ctx, 1)
		circuitbreaking.Report(l.circuitBreaker, err)
		return nil, op.Error(err, "reserving postgres conn")
	}

	lockID := hashLockID(l.namespace, key)
	op.Set(keys.LockIDKey, lockID)
	var fence sql.Null[uint64]
	if scanErr := conn.QueryRowContext(ctx, queryAcquireSession, lockID).Scan(&fence); scanErr != nil {
		// The lock may have been granted before the statement failed, and a session
		// lock survives its statement's rollback, so the conn cannot be reused.
		if discardErr := discardConn(conn); discardErr != nil {
			op.Acknowledge(discardErr, "discarding postgres conn after failed advisory lock")
		}
		l.errCounter.Add(ctx, 1)
		circuitbreaking.Report(l.circuitBreaker, scanErr)
		return nil, op.Error(scanErr, "calling pg_try_advisory_lock")
	}

	if !fence.Valid {
		if closeErr := conn.Close(); closeErr != nil {
			op.Acknowledge(closeErr, "returning postgres conn to pool after contention")
		}
		l.contendCounter.Add(ctx, 1)
		l.circuitBreaker.Succeeded()
		return nil, distributedlock.ErrLockNotAcquired
	}

	token := identifiers.New()
	h := &lock{
		locker:    l,
		conn:      conn,
		key:       key,
		token:     token,
		fence:     fence.V,
		lockID:    lockID,
		ttl:       ttl,
		expiresAt: time.Now().Add(ttl),
	}

	l.mu.Lock()
	l.outstanding[token] = h
	l.mu.Unlock()

	l.acquireCounter.Add(ctx, 1)
	l.circuitBreaker.Succeeded()
	return h, nil
}

// Ping implements distributedlock.Locker by pinging the underlying read DB.
func (l *Locker) Ping(ctx context.Context) error {
	return l.readDB.PingContext(ctx)
}

// Close releases all outstanding locks held by this Locker. After Close, individual
// Lock handles will see ErrLockNotHeld on Release/Refresh.
func (l *Locker) Close() error {
	l.mu.Lock()
	outstanding := l.outstanding
	l.outstanding = make(map[string]*lock)
	l.mu.Unlock()

	var firstErr error
	for _, h := range outstanding {
		if err := h.releaseLocked(context.Background()); err != nil && firstErr == nil {
			firstErr = err
		}
	}
	return firstErr
}

// Shutdown is Close under the name a do container calls, and it
// stops waiting when ctx is done.
func (l *Locker) Shutdown(ctx context.Context) error {
	return l.closing.Do(ctx, l.Close)
}

// release runs the unlock SQL on the dedicated conn and returns it to the pool.
// It removes the handle from the Locker's outstanding map.
//
// It reports its outcome to the circuit breaker but never asks it for permission.
// An advisory lock has no server-side expiry, so a release refused by an open
// breaker would pin the lock and its pooled conn until Close. An unlock that fails
// discards the conn, which frees both.
func (l *Locker) release(ctx context.Context, h *lock) error {
	ctx, op := l.o11y.Begin(ctx,
		observability.WithValue(keys.LockKeyKey, h.key),
		observability.WithValue(keys.LockIDKey, h.lockID),
	)
	defer op.End()

	defer op.Time(ctx, nil, l.latencyHist)()

	l.mu.Lock()
	if _, ok := l.outstanding[h.token]; !ok {
		l.mu.Unlock()
		return distributedlock.ErrLockNotHeld
	}
	delete(l.outstanding, h.token)
	l.mu.Unlock()

	// If the TTL has already elapsed the caller no longer owns the lock, but the
	// underlying advisory lock/conn is still pinned — free it so it isn't leaked,
	// then report the lock as no longer held per the Lock contract.
	if h.expired() {
		if err := h.releaseLocked(ctx); err != nil {
			l.errCounter.Add(ctx, 1)
			circuitbreaking.Report(l.circuitBreaker, err, isUnlockNotHeld)
			return op.Error(err, "releasing expired postgres advisory lock")
		}
		l.circuitBreaker.Succeeded()
		return distributedlock.ErrLockNotHeld
	}

	if err := h.releaseLocked(ctx); err != nil {
		l.errCounter.Add(ctx, 1)
		circuitbreaking.Report(l.circuitBreaker, err, isUnlockNotHeld)
		return op.Error(err, "releasing postgres advisory lock")
	}

	l.releaseCounter.Add(ctx, 1)
	l.circuitBreaker.Succeeded()
	return nil
}

// refresh validates that the underlying conn is still alive. Postgres advisory
// locks have no native TTL; refreshing is purely a liveness check that lets the
// caller bump their local TTL bookkeeping.
func (l *Locker) refresh(ctx context.Context, h *lock, ttl time.Duration) error {
	ctx, op := l.o11y.Begin(ctx,
		observability.WithValue(keys.LockKeyKey, h.key),
		observability.WithValue(keys.LockIDKey, h.lockID),
		observability.WithValue(keys.LockTTLKey, ttl),
	)
	defer op.End()

	if ttl <= 0 {
		return distributedlock.ErrInvalidTTL
	}
	if l.circuitBreaker.CannotProceed() {
		return circuitbreaking.ErrCircuitBroken
	}

	defer op.Time(ctx, nil, l.latencyHist)()

	l.mu.Lock()
	_, stillHeld := l.outstanding[h.token]
	l.mu.Unlock()
	if !stillHeld {
		// Hands the call back: postgres was never asked.
		l.circuitBreaker.Succeeded()
		return distributedlock.ErrLockNotHeld
	}

	// A lock whose TTL has elapsed can no longer be refreshed. Drop it from the
	// outstanding set and free the pinned advisory lock/conn, then report it as no
	// longer held so the caller reacquires rather than assuming continued ownership.
	if h.expired() {
		l.mu.Lock()
		delete(l.outstanding, h.token)
		l.mu.Unlock()
		err := h.releaseLocked(ctx)
		circuitbreaking.Report(l.circuitBreaker, err, isUnlockNotHeld)
		if err != nil {
			observability.AcknowledgeError(err, l.o11y.Logger(), nil, "releasing expired postgres advisory lock during refresh")
		}
		return distributedlock.ErrLockNotHeld
	}

	// SELECT 1 verifies the conn is alive without altering server state.
	var one int
	if err := h.conn.QueryRowContext(ctx, queryPing).Scan(&one); err != nil {
		l.errCounter.Add(ctx, 1)
		circuitbreaking.Report(l.circuitBreaker, err)
		return distributedlock.ErrLockNotHeld
	}

	l.refreshCounter.Add(ctx, 1)
	l.circuitBreaker.Succeeded()
	return nil
}

// lock is the postgres-backed Lock handle. Each handle owns a dedicated *sql.Conn.
type lock struct {
	locker    *Locker
	conn      *sql.Conn
	expiresAt time.Time
	key       string
	token     string
	fence     uint64
	lockID    int64
	ttl       time.Duration
}

// expired reports whether the lock's TTL has elapsed. Postgres advisory locks have
// no server-side expiry, so we track it client-side to honor the Lock contract's
// TTL semantics (mirroring the redis/memory backends): once expired, the handle is
// treated as no longer held.
func (l *lock) expired() bool {
	return time.Now().After(l.expiresAt)
}

// Key implements distributedlock.Lock.
func (l *lock) Key() string { return l.key }

// TTL implements distributedlock.Lock.
func (l *lock) TTL() time.Duration { return l.ttl }

// Token implements distributedlock.Lock.
func (l *lock) Token() uint64 { return l.fence }

// Release implements distributedlock.Lock.
func (l *lock) Release(ctx context.Context) error {
	return l.locker.release(ctx, l)
}

// Refresh implements distributedlock.Lock.
func (l *lock) Refresh(ctx context.Context, ttl time.Duration) error {
	if err := l.locker.refresh(ctx, l, ttl); err != nil {
		return err
	}
	l.ttl = ttl
	l.expiresAt = time.Now().Add(ttl)
	return nil
}

// releaseLocked runs the unlock SQL and returns the conn to the pool. It does not
// touch the Locker's outstanding map — the caller must do that under the Locker
// mutex before calling this method.
func (l *lock) releaseLocked(ctx context.Context) (err error) {
	defer func() {
		if err != nil {
			// The unlock did not complete (e.g. an already-canceled ctx makes database/sql
			// return without touching the wire), so this session may still hold the advisory
			// lock. Returning the conn healthy to the pool would leak the lock until the conn
			// ages out. Force the driver to discard the connection instead: closing the
			// physical connection ends the Postgres session and releases all locks it held.
			if discardErr := discardConn(l.conn); discardErr != nil {
				observability.AcknowledgeError(discardErr, l.locker.o11y.Logger(), nil, "discarding postgres conn after failed unlock")
			}
			return
		}

		if closeErr := l.conn.Close(); closeErr != nil {
			observability.AcknowledgeError(closeErr, l.locker.o11y.Logger(), nil, "returning postgres conn to pool")
		}
	}()

	var unlocked bool
	if err = l.conn.QueryRowContext(ctx, queryReleaseSession, l.lockID).Scan(&unlocked); err != nil {
		return platformerrors.Wrap(err, "calling pg_advisory_unlock")
	}

	if !unlocked {
		// pg_advisory_unlock returns false when the current session did not hold the
		// advisory lock. We believed we held it (it was in the outstanding set), so this
		// is a real inconsistency — surface it rather than reporting a clean release. The
		// deferred handler will discard the suspect connection.
		err = errUnlockNotHeld
		return err
	}

	return nil
}

// discardConn closes conn's physical connection rather than returning it to the
// pool, which ends its session and frees every lock the session holds.
func discardConn(conn *sql.Conn) error {
	if err := conn.Raw(func(any) error { return driver.ErrBadConn }); err != nil && !stderrors.Is(err, driver.ErrBadConn) {
		return err
	}

	return nil
}

// hashLockID derives a stable int64 lock id from a (namespace, key) pair using
// FNV-64a. The namespace prefix lets independent services share a Postgres cluster
// without colliding on the advisory-lock id space.
func hashLockID(namespace int32, key string) int64 {
	h := fnv.New64a()
	var buf [4]byte
	binary.BigEndian.PutUint32(buf[:], uint32(namespace))
	_, _ = h.Write(buf[:])
	_, _ = h.Write([]byte(key))
	return int64(h.Sum64())
}
