package postgres

// The advisory-lock statements this package issues, collected so the exact SQL
// is reviewable in one place rather than inline at each call site.
//
// Session-scoped (queryAcquireSession, queryReleaseSession) and
// transaction-scoped (queryLockXact, queryTryLockXact) locks are different
// Postgres primitives and are not interchangeable: a session lock outlives its
// transaction and must be released explicitly, while an xact lock is released
// by the server when the transaction ends. Each takes the lock ID as $1.
//
// The fencing token is pg_current_xact_id(), and it must be read after the lock
// is granted, never before or alongside: a transaction that drew its ID and then
// waited could take the lock after a holder with a higher one. The CASE in the
// non-waiting statements guarantees that order, and keeps a contended attempt
// from consuming a transaction ID. The ID is an xid8, which has no driver type of
// its own here, so it travels as text.
const (
	// queryAcquireSession takes a session-level advisory lock without waiting,
	// returning the fencing token, or NULL if it was not granted. The matching
	// release must run on the same connection.
	queryAcquireSession = `SELECT CASE WHEN pg_try_advisory_lock($1) THEN pg_current_xact_id()::text END`

	// queryReleaseSession releases a session-level advisory lock, returning
	// false when the current session did not hold it.
	queryReleaseSession = `SELECT pg_advisory_unlock($1)`

	// queryLockXact takes a transaction-scoped advisory lock, blocking
	// server-side until it is granted. It is released with the transaction.
	queryLockXact = `SELECT pg_advisory_xact_lock($1)`

	// queryTryLockXact takes a transaction-scoped advisory lock without
	// waiting, returning the fencing token, or NULL if it was not granted.
	queryTryLockXact = `SELECT CASE WHEN pg_try_advisory_xact_lock($1) THEN pg_current_xact_id()::text END`

	// queryXactFence reads the fencing token of a lock queryLockXact has already
	// been granted in the same transaction.
	queryXactFence = `SELECT pg_current_xact_id()::text`

	// queryPing is the liveness probe for a held connection.
	queryPing = `SELECT 1`
)
