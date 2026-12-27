/*
Package idempotency runs work at most once per client-supplied key.

It exists for the case where a client sends a request, never sees the response,
and retries — and the work in between spent real money. Without a key the
server cannot tell that second request apart from a deliberate second purchase,
so it charges the card twice.

# The client mints the key

This is the part most easily read backwards. The server never issues a key.
The client generates one before its first attempt and reuses that same value on
every retry of the same logical operation:

	ctx, _ := idempotency.WithNewKey(ctx)   // once, OUTSIDE the retry loop

	err := policy.Do(ctx, func(ctx context.Context) error {
		return send(ctx, req)               // every attempt carries the same key
	})

That ordering is the whole contract. A key minted inside the retry loop is a
new key per attempt, which looks like protection and provides none. Nothing on
the server can detect the mistake, because a retry and a deliberate duplicate
are byte-identical.

Because a timed-out request never returns anything, there is deliberately no
round trip to acquire a key. The client already has it.

# What it guarantees

At-most-once *effect*, not exactly-once. Those differ, and the gap is worth
naming:

  - A result that was recorded is replayed instead of re-run.
  - Work that has started and not reported back is refused with ErrInFlight,
    because "did it happen?" is unanswerable and running it again is the worse
    guess.
  - A key reused for a different request is reported with
    ErrFingerprintMismatch rather than answered with the earlier result.

What it cannot promise: work that has its effect and then fails. The charge
landed, the error came back, nothing was recorded, and the retry charges again.
Recording failures instead would be worse — a transient error would be pinned
for the whole TTL and the client could never succeed. See WithRecordable.

# The claim

Do takes a short lock, re-reads, writes an in-flight record, and releases. The
work itself runs outside the lock:

 1. read the record; replay, refuse, or continue
 2. lock -> re-read -> write the claim -> unlock
 3. run the work
 4. record the result, or release the claim

The obvious alternative — hold the lock for the whole execution and let the
lock itself mean "in flight" — is wrong here for four separate reasons, any one
of which is disqualifying:

The postgres ScopedLocker runs its callback inside a database transaction.
Holding the work there means an open transaction per in-flight request: pool
exhaustion, blocked vacuums, replication lag.

The postgres advisory lock folds the key into an int64, so unrelated keys can
collide. Under a held lock a collision answers a legitimate request with a
refusal; under a short one it costs a sub-millisecond wait.

The generic scoped adapter's default TTL is thirty seconds. Any work slower
than that loses mutual exclusion while still running — precisely the failure
this package exists to prevent.

A lock leaves no evidence. When a process is killed mid-execution the lock
evaporates and the retry runs the work again. A record with its own TTL
survives, and the retry is correctly refused until it expires.

# Two records, one owner

Every execution writes twice: a claim, then an outcome. The claim carries a
ClaimID, and only its owner may complete or release it.

That check is not ceremony. If work outruns InFlightTTL, the claim expires,
someone else claims the key, and the original execution finishes into a slot it
no longer owns. Writing anyway would hand the new owner a result from a
different execution. Instead the write is skipped and idempotency_claims_lost
counts it.

That counter is the one to alert on. It is the only remaining path to a
duplicate effect, and it always means the same thing: InFlightTTL is too short
for the work it guards.

# Whose key it is

A client chooses its own keys, so a key says nothing about who sent it: two
tenants numbering their orders will both send order-1001. Records and locks are
therefore addressed by principal and key together,

	prefix + hex(sha256(principal)) + ":" + key

with the lock's key carrying a further "lock:" after the prefix. Two principals
cannot reach the same record, whatever keys and fingerprints they send, and one
cannot learn that another has used a key.

Do takes the principal through WithPrincipal. The transport adapters require an
extractor for it at construction, and NoPrincipal is how a deployment with a
single global key space says so. An empty principal names that shared space too,
so an extractor should return an error, not "", for a caller it cannot identify
and does not want sharing records with every other such caller.

The principal must be stable across a retry. A user or tenant ID is; a session
or access token that may be refreshed between attempts is not, and would run the
work again.

# Store failure policy

When the store or the locker cannot be reached, the two available answers fail
in opposite directions, so the choice belongs to the caller. FailClosed (the
default) refuses the request with an error satisfying
errors.Is(err, ErrStoreUnavailable), whether it was the read or the claim's
write that failed: a brief outage becomes downtime rather than duplicate
charges. FailOpen runs the work anyway, trading the guarantee for availability.

For anything that moves money, FailClosed is the answer. For a store whose
outage is more expensive than a duplicate, FailOpen exists.

Under FailOpen an outage usually takes out the claim as well as the read — a
redis that cannot answer Get cannot answer Set either — so the work runs
unguarded: no claim is held, no result is recorded, and the result is returned
as if it had been. A request whose own context is already done is refused
rather than run unguarded; that is a disconnect, not an outage.

An outage, for either policy, is failing to learn the key's state or to
establish the claim: the record cannot be read, the claim cannot be written, or
the lock cannot be taken. It is never a lock that was taken and then could not
be let go. See the next section.

# When the lock will not let go

The scoped lock reports a failed release through the same error as a failed
acquisition, joined onto the result of the work done under it. By then that
work is done: the claim is written, or a completed, in-flight or mismatched
record was found, or the result is stored. Do carries on with that outcome and
logs the release failure; it does not run the work for a key it has just seen
answered, and it does not refuse a request whose claim is already in the store.
Either would strand the claim until InFlightTTL, after which a retry finds no
record and runs the work a second time.

What a failed release leaves behind is the lock, not the claim, and the lock
frees itself: a redis or memory lock expires on its TTL, and the postgres lock
ends with its transaction. Until then other callers for the key wait in the
lock rather than proceed, and each re-reads the record once it has the lock, so
the delay cannot become a second execution.

The release failure that does say something is the lock having expired before
it was released: the critical section may not have been exclusive, and a
second caller may have claimed alongside this one. The ownership check at
commit is what catches that, on idempotency_claims_lost. The scoped adapter
counts every failed release on scoped_lock_release_failures.

A claim is stranded only when the commit or the release after the work cannot
reach the store at all, or the process dies mid-work. It then refuses retries
with ErrInFlight until InFlightTTL lapses, and a retry after that runs the
work again — the at-most-once gap that idempotency_record_failures counts.

# Client disconnects

A client that times out mid-request cancels its request context, and the work
usually finishes anyway. The commit, and the release that follows failed work,
therefore run on a context detached from the request's cancellation and
bounded by a short timeout of their own. The record lands, and the retry
replays it rather than being refused for InFlightTTL and then running the work
a second time.

# Choosing TTLs

InFlightTTL is a deadline for the work, not a tuning knob. Set it above the
worst case, not the average — every execution slower than it can produce a
duplicate. Two minutes suits a request-shaped workload.

TTL is how long a client may usefully retry. A day is the common answer and
matches what payment providers publish. Longer costs storage; shorter means a
late retry re-executes.

Endpoints that disagree about that answer do not need a Manager each: Do takes
WithCallTTL, which overrides the retention of one call's record. InFlightTTL has
no per-call equivalent on purpose — it bounds how long a dead process blocks a
retry, which is a property of the deployment rather than of the call.

InFlightTTL is also how long a client is refused after a process dies
mid-execution. Nothing better is possible: with the outcome unknown, refusing
is the conservative answer.

# What T must be

The store is a cache.Cache, and the redis provider serializes with
cache.NewDefaultCodec, which is CBOR. So T must be a concrete struct with
exported fields. CBOR will not carry an interface-typed field; a T that has one
needs the redis provider built with cache.NewGobCodec and the field's concrete
types registered with gob.

CBOR is forgiving in a way that matters here: it ignores fields it does not
know and zero-fills the ones it cannot find. A record written before a field of
T was renamed therefore decodes without error, with that field zeroed, and
would replay as a plausible but wrong answer for as long as the TTL lasts.

Every record carries a Version for exactly that reason. A record written under
a different version reads as a miss rather than being misread, so changing the
shape of T is a deploy concern rather than an outage: keys from the old shape
run their work again. The version is the caller's to bump, with
WithRecordVersion, whenever T changes in a way the zero value would not answer
correctly — a field renamed, retyped, or given a new meaning. A new field whose
zero value is right for old records needs no bump.

A hard decode failure cannot be told apart from a connection failure through
the cache interface, so it follows the store failure policy rather than being
treated as a miss.

The memory provider is for tests. It hands back the live pointer with no
defensive copy — never mutate a record read from the store — and it needs
cache/memory's WithJanitor to reclaim a long TTL, since a key written once and
never read again is never lazily evicted. Redis is the production answer.

# The locker matters

The noop locker acquires unconditionally. With it, replay still works — which
covers the ordinary timeout-then-retry case — but two genuinely concurrent
requests can both claim and both execute. The locker argument is required and
has no default so that nobody arrives there by accident.

The redis locker keeps a fencing counter for every distinct lock key and never
expires it, so with it each idempotency key leaves one small key in Redis for
good. See distributedlock/redis before pairing it with an unbounded key space.

# Watching it

	idempotency_claims_lost      the alert. Work outran InFlightTTL and the
	                             claim was taken by someone else.
	idempotency_record_failures  the effect happened, the record did not land,
	                             and a retry will run the work again.
	idempotency_requests         by outcome: executed, replayed, in_flight,
	                             mismatch. The four sum to the request total.
	idempotency_store_errors     store health.
	idempotency_stale_records    records ignored for carrying another version;
	                             expected to spike once after a shape change
	                             and then return to zero.
	idempotency_latency_ms       Do, end to end.

A steady stream of in_flight without matching executed usually means work is
dying mid-execution. mismatch is always a client bug.

# Transports

This package knows nothing about HTTP or gRPC. idempotency/http and
idempotency/grpc adapt it to each, and each ships both halves — the server
middleware or interceptor, and the client transport or interceptor that stamps
the key — so the header name and metadata key are defined once.

# Upgrading from v2

The key layout changed: v2 stored a record under prefix + key, without the
principal. A v3 Manager does not find v2's records, NoPrincipal included, so a
request completed under v2 and retried under v3 runs its work again. The old
records expire on their own TTL, 24 hours by default, and nothing needs
migrating. During a rolling deploy, instances on either side of the upgrade see
neither each other's records nor each other's locks. Where a duplicate effect is
unacceptable, stop accepting keyed requests on v2 and let clients' retry window
pass before serving them from v3.

WithPrincipalExtractor is gone from idempotency/http and idempotency/grpc. Pass
the same function as the second argument of NewMiddleware or
NewUnaryServerInterceptor, or NoPrincipal if there was none. A function given to
idempotency/http's WithFingerprint now takes the principal between the request
and the body.

A different principal sending a key already in use was refused as a mismatch
under the default fingerprint. It now runs its own work.
*/
package idempotency
