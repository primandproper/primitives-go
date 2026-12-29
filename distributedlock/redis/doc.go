/*
Package redis implements distributedlock.Locker with a single Redis key per
lock.

# What it guarantees

Acquire is a Lua script that sets a prefixed key to a freshly generated ownership
token if the key does not exist, with the TTL as the key's expiry — so the TTL is
enforced by Redis rather than by the holder, and a process that dies mid-hold
releases the lock when the key expires rather than when somebody notices.

Release and Refresh are Lua scripts that compare the token before acting, which
is what stops one caller releasing or extending a lock that has already expired
and been taken by another. Either reports distributedlock.ErrLockNotHeld when the
token no longer matches. A held lock whose TTL lapses is indistinguishable, from
inside, from one still held: the handle's TTL is what was asked for, not what
remains, so work that may outlive its TTL has to Refresh.

# Fencing tokens

The same script draws the lock's fencing token by incrementing a counter stored
beside the lock, at the lock's key plus ":fence". Three things follow:

  - The counter never expires, because one that did would start again at 1 below
    tokens already recorded. Every distinct lock key therefore leaves one small
    key in Redis for good. Keep lock names to a bounded set, delete the
    counters of names that will not be used again, or take the lock with
    AcquireUnfenced (distributedlock.WithoutFencing on a scoped locker), which
    has no token and no counter.
  - A lock must not be named another lock's name plus ":fence". It would share
    that lock's counter key, and one or both would become impossible to acquire.
  - On a cluster, both keys have to live in one hash slot. Where the plain name
    would not, the counter's name carries a hash tag, usually
    "{<lock key>}:fence". A KeyPrefix with a hash tag of its own, such as
    "{locks}:", keeps the plain name on single-node and cluster alike, at the
    cost of putting every lock in one slot.

A cluster is inferred from more than one address. One reached through a single
address has to be declared with cfg.Cluster, or Acquire fails with CROSSSLOT.

Tokens are only as durable as the counter. A failover to a replica that had not
received the last increment, or a flush or eviction, can repeat or lower them.

# What it does not guarantee

Exclusivity rests on that one key, on one Redis. This is not Redlock — nothing
here takes a quorum across independent nodes — so the lock is only as durable as
the key. Redis replication is asynchronous, so a failover that promotes a replica
which has not yet received the SET can hand the same lock to a second caller, and
neither caller is told. Where two simultaneous holders would be a correctness
failure rather than a wasted duplicate, the lock is not the last line of defense;
the work underneath it also needs to be idempotent, or fenced by something the
database enforces. The fencing token covers the common case, a holder that
outlived its TTL, but not that failover: the counter replicates no sooner than
the lock does, so both callers can hold the same token.

Contention and unavailability are different answers. A key already held reports
ErrLockNotAcquired and counts as a healthy round trip — the backend answered.
A Redis that cannot be reached trips the circuit breaker, and an Acquire or
Refresh made while it is open reports circuitbreaking.ErrCircuitBroken rather than
a failure to acquire, so a caller cannot read an outage as contention. Release is
always attempted, breaker open or not.

There is no waiting. Acquire either takes the lock or returns immediately; a
caller that wants to queue composes retry itself, or uses the parent package's
ScopedLocker, which does that polling for it.

Keys are prefixed (default "lock:"), so what is written to Redis is not the key
the caller named. Spans carry both.

# TLS

The connection is plaintext by default. Set cfg.TLS.Enabled to encrypt it, with
cfg.TLS.CAFile when the server's certificate is not from a public CA; see
config.ClientTLS. cfg.DB selects a database other than 0, which only a server that
is not a cluster has.
*/
package redis
