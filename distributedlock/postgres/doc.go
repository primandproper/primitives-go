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
// the dedicated session ends (a network failure, or Locker.Close). Another process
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
// Each Acquire reserves a dedicated *sql.Conn from the database client's pool so
// that the matching pg_advisory_unlock targets the same session. The Locker tracks
// outstanding connections internally and releases all of them on Close.
//
// Release is always attempted, even while the circuit breaker is open: with no
// server-side expiry, a refused release would leave the lock held and its
// connection pinned. If the unlock fails, the connection is discarded, which ends
// the session and the lock with it.
package postgres
