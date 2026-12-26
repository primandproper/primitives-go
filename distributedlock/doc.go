// Package distributedlock provides a pessimistic mutual-exclusion atom for
// coordinating exclusive access to a named resource across processes. Provider
// implementations live in subpackages and are selected at runtime via
// distributedlock/config.
//
// The interface is intentionally narrow: Acquire/Release/Refresh, with no built-in
// retry loop or queueing. Callers compose Acquire with platform/retry, the platform
// circuit breaker, or their own backoff strategy. Higher-level concerns such as
// leader election, distributed cron, and exactly-once batch execution are
// compositions on top of this atom and live in consuming applications, not in
// platform.
//
// For the common run-fn-while-held shape, ScopedLocker (WithLock/TryWithLock)
// removes the handle entirely: the lock is released when fn returns, panics
// included. The postgres provider implements it natively with
// transaction-scoped advisory locks — waiters queue server-side, a crashed
// holder's lock dies with its connection, and no session or connection is
// pinned beyond fn's duration. Any other Locker gains the same surface through
// the NewScopedLocker adapter, which polls a contended WithLock on a
// configurable interval that backs off exponentially and is jittered, so a
// crowd of waiters on one key does not hammer the underlying store. Prefer
// ScopedLocker unless the hold genuinely must
// outlive a function scope (e.g. a lock held across asynchronous work), where
// the raw Acquire/Release handle remains the right tool.
//
// Both ScopedLocker implementations emit the same shape of telemetry, so a
// dashboard survives a provider swap: a span covering the whole
// acquire-run-release operation, plus acquire, contention, and error counters
// and a latency histogram. Contention is counted once per call in both, even
// though the generic adapter reaches it by polling and postgres by waiting
// server-side; the adapter additionally reports how long it waited
// (scoped_lock_wait_ms) and how many polls that took. Watch
// scoped_lock_release_failures in particular: it means a lock's TTL elapsed
// while fn was still running, so mutual exclusion was not actually held for
// the whole call.
//
// # Fencing
//
// A lock with a TTL cannot stop a holder that stalls past it: A pauses, the lock
// expires, B acquires it, and A resumes and writes. What can stop A is the
// datastore being written to, given a number to compare. Lock.Token is that
// number — it increases with every successful acquisition of a key — and inside a
// scoped fn TokenFromContext returns it.
//
// Store the token with the write, and reject a write whose token is lower than
// the stored one:
//
//	token, ok := distributedlock.TokenFromContext(ctx)
//	// ...
//	res, err := db.ExecContext(ctx, `
//		UPDATE reports SET body = $1, fence = $2
//		WHERE id = $3 AND fence <= $2`, body, token, id)
//	// Zero rows affected: a later holder has already written.
//
// The comparison has to happen in the same atomic step as the write; reading the
// stored token first and writing second reopens the window. Equal tokens are
// accepted, since one holder may write more than once.
//
// Tokens are comparable only among acquisitions of one key through one backend.
// Changing provider, or losing the backend's state, can make them go backwards;
// each provider's package doc says when. The noop provider's are all zero.
//
// # Renewal and loss
//
// By default the scoped adapter acquires once and does not refresh, so the TTL
// has to exceed fn's worst case. WithAutoRefresh refreshes the lock at a third
// of its TTL while fn runs, and cancels fn's context with a cause satisfying
// errors.Is(context.Cause(ctx), ErrLockLost) if the lock is lost. That tells a
// holder to stop; it does not stop one that is not looking at its context, so it
// complements fencing rather than replacing it.
//
// # Providers
//
// Provider semantics differ in one important respect: the redis and memory providers
// enforce TTLs natively, while the postgres provider's TTL is advisory only — the
// underlying pg_advisory_lock is held until either Release is called or the
// dedicated session is closed. See distributedlock/postgres for details.
//
// Everything else about a Locker and a ScopedLocker is meant to be the same
// answer whichever provider is configured, and distributedlock/distributedlocktest
// is where that is written down and enforced: one suite, run against every
// implementation here, and available to anyone writing another. A provider
// that departs from the contract — the advisory TTL above is the only one that
// does today — says so at its call to the suite rather than in prose.
package distributedlock
