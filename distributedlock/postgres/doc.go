// Package postgres implements distributedlock.Locker against PostgreSQL session-
// scoped advisory locks (pg_try_advisory_lock). It uses an existing
// platform/database.Client for connection management.
//
// TTL semantics: PostgreSQL advisory locks have no native TTL, so this provider
// enforces the TTL client-side. Acquire stamps an expiry, Expired reports against
// it, and Refresh both verifies the underlying session is alive and extends the
// expiry by the TTL it is given.
//
// What that does and does not buy you is worth being precise about. The expiry is
// this process's own bookkeeping: it stops a caller from believing it still holds
// a lock it has held past its TTL. It is not enforced by the database, so a
// process that ignores Expired keeps the advisory lock until Release is called or
// the Locker's session ends (a network failure, or Locker.Close). Another process
// will not acquire the lock merely because the first one's TTL lapsed — for a
// hard, server-side bound, use a lease table rather than advisory locks.
//
// Fencing tokens are transaction IDs: pg_current_xact_id(), read on the
// connection that takes the lock once it is granted. The server hands those out
// in increasing order, so this needs no table or sequence of its own. It does
// need PostgreSQL 13 and a primary, since a standby cannot assign one. Tokens
// are shared by the whole cluster and jump by however many transactions ran in
// between. They do not survive a move to another cluster: after a dump and
// restore, logical replication, or a failover that lost recent commits, new
// tokens can be lower than ones already recorded.
//
// Each successful acquisition consumes one transaction ID. For ScopedLocker it
// belongs to the transaction that stays open while fn runs, so vacuum cannot
// clean up rows that die after it until fn returns. Keep scoped holds short on a
// busy database, or take a long one through Locker, which holds no transaction.
//
// # Connections
//
// Every lock a Locker holds is on one connection, reserved from the database
// client's write pool by the first Acquire and returned when the last lock is
// released. A Locker therefore costs the pool one connection however many locks it
// holds, and needs no client of its own. Its statements take turns on that
// connection.
//
// The locks share the connection's fate. If it is lost, all of them are: each
// handle reports ErrLockNotHeld the next time it is used, and the next Acquire
// connects again. Until then nothing tells a holder, and another process can take
// the lock. Refresh is how a holder finds out.
//
// Canceling the context given to Acquire, Refresh or Release ends a wait for the
// connection, except in Release, but never a statement already sent, which has a
// deadline of its own. Canceling the statement would close the connection and drop
// every other lock on it. Acquire and Release wait for theirs to finish. Refresh
// returns its context's error, which does not mean that the lock was lost.
//
// Release is always attempted, even while the circuit breaker is open or when its
// context is done: with no server-side expiry, a refused release would leave the
// lock held. If the unlock fails while the connection still works, Release returns
// the error and the Locker retries the unlock on later calls. The lock is freed at
// the latest when no other lock is held, because the connection is then closed.
//
// None of this applies to ScopedLocker, where each call in flight occupies a
// connection of its own until fn returns.
package postgres
