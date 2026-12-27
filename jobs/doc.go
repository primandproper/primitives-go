/*
Package jobs supplies the lifecycle around background work: a bounded pool of
workers consuming a queue, and a scheduler that runs periodic work once across a
fleet.

messagequeue publishes and subscribes. It has nothing to say about how many
messages you handle at once, what happens to one that keeps failing, or how to
keep three replicas from all running the nightly reconcile. Those are the parts
every service reimplements, and the parts it gets subtly wrong. Nearly all of it
is composed from primitives that already exist in this module — messagequeue,
retry, distributedlock, clock — so the package is mostly a shape rather than
machinery. The one thing it brings from outside is robfig/cron's expression
parser, which the Scheduler's calendar schedules are built on.

# Queue workers

Pool binds a messagequeue.Consumer to a Handler:

	pool, err := jobs.NewPool(ctx, &jobs.PoolConfig{
		Topic:       "orders",
		Concurrency: 16,
	}, consumerProvider, handleOrder, jobs.WithPoolDeadLetter(deadLetter))
	if err != nil {
		return err
	}

	go pool.Run()
	defer func() { _ = pool.Close(shutdownCtx) }()

A returned error retries with backoff from retrycfg.Config; past MaxAttempts the
message is dead-lettered. An error wrapped with retry.Unretryable skips the
remaining attempts and goes straight there, which is what a payload that fails
to parse deserves — it will fail to parse three more times, and each of those
attempts is latency the healthy messages behind it spend waiting.

# What the pool trades away

A messagequeue.Consumer calls its handler serially by default, and raising that
gains nothing on a one-partition Kafka topic, so concurrency that works on every
transport needs the handler to return before the work is done. Pool's handler hands
the payload to a worker and returns nil immediately.

That moves ownership of the message from the transport to this package. For a
transport that acknowledges when its handler returns, the message is
acknowledged before it has been processed: a crash loses whatever is in flight,
and redelivery is not the safety net it would be for a serial consumer. The
retry and dead-letter paths are what replaces it, and Concurrency is what bounds
the exposure — the work channel is unbuffered, so the consumer blocks rather
than reading ahead. Precisely, a crash can lose Concurrency+1 messages: one per
busy worker, plus the one the consumer is blocked handing over. The point is
that the bound is a small constant you choose, not the transport's prefetch.

Close drains: the consumer is stopped first, the workers are retired only once
it has returned and can hand out no more, and each finishes what it is already
holding. This is the same lesson as outbox.Relay.Run and
eventcapture.Recorder.Run, and the reason Run takes no context — tied to a
server context it would stop mid-message the instant that context was canceled,
which is precisely the wrong moment.

A message the consumer reads after that point is rejected rather than dropped,
so the transport does not record it as handled.

# When the consumer stops

A consumer can stop by itself: the subscription does not exist, a permission is
missing, the broker gave up. The Pool then drains and Run returns, rather than
idling with live workers and nothing to give them. Done is closed and Err says
why, wrapping ErrConsumerStopped:

	select {
	case <-ctx.Done():
	case <-pool.Done():
		return pool.Err()
	}

The Pool does not restart by itself, because the usual reasons do not go away by
themselves and a process that exits is easier to notice than one that retries. It
has closed its consumer, so an owner that does want to go on builds another Pool on
the same provider, after a wait. One built by jobscfg.NewPool has closed its
provider too, and is rebuilt the same way it was built.

# Dead letters

A message that exhausts its attempts is wrapped in a DeadLetter envelope — the
payload plus why it died — and handed to a DeadLetterFunc. NewTopicDeadLetter
publishes to a queue topic; anything else (a table, an object store, a pager)
is a function.

Without one the Pool has no terminal destination and drops the message, logging
at error level and incrementing jobs_pool_messages_dropped. That is a
defensible choice for a topic whose individual messages are worthless and a
silent data-loss bug for every other topic, so the counter is worth an alert
either way.

The envelope is not wire-compatible with the source topic: replaying means
reading a DeadLetter, decoding its Payload, and publishing those bytes back.
The failure is the only reason the record exists, so it travels with the payload in
one body, rather than in message attributes that a broker limits in size and that a
DeadLetterFunc writing to a table has no use for.

# Draining several topics

A worker process almost always drains more than one topic, and supervising
several pools has a failure mode that running one does not. Building the third
pool fails while the first two are already consuming: the constructor returns an
error, the caller starts unwinding, and two pools are still holding broker
connections and pulling messages off topics that nothing is going to finish
handling. A process on its way out is still taking work.

PoolGroup makes that start all-or-nothing:

	group, err := jobs.NewPoolGroup(ctx, []jobs.PoolSpec{
		{Topic: "orders", Config: &orderPool, Handler: handleOrder},
		{Topic: "invoices", Config: &invoicePool, Handler: handleInvoice},
		{Topic: "emails", Handler: handleEmail},
	}, consumerProvider, jobs.WithPoolGroupDeadLetter(deadLetter))
	if err != nil {
		return err
	}

	if err = group.Start(ctx); err != nil {
		return err
	}
	defer func() { _ = group.Close(shutdownCtx) }()

Either every pool is running when Start returns nil, or none is when it returns
an error: a build failure drains whatever came up before returning. That drain
is bounded by WithPoolGroupDrainTimeout rather than by the caller's context, and
the bound is the point — Start is about to return an error and the process is
about to exit, so it only has to be long enough for the handlers already in
flight, not for a graceful stop.

Running includes surviving the first moments. A broker may accept a consumer and
refuse it only once it consumes, so Start watches the pools for
WithPoolGroupStartupGrace, a second by default, and a consumer that stops in that
time fails the start like a build failure does. PoolGroup.Done and PoolGroup.Err
report one that stops later; the group's other pools keep running until its owner
closes it.

Most of what can go wrong is settled before any of it, though. NewPoolGroup
copies, defaults, and validates every config, and rejects a duplicate topic —
a ConsumerProvider hands out one consumer per topic, so the second pool could
not have been built anyway. What is left for Start is the broker itself. The
copy is also why one *PoolConfig may back every spec: each pool gets its own
topic written onto its own copy, rather than all of them ending up on whichever
topic was assigned last.

A group is single-use. Close is final, and so is a failed Start, because a Pool
cannot be restarted either — its stop channel is closed for good.

PoolGroup is not a service.Runner and cannot be one: Runner.Run reports nothing,
which is exactly what an all-or-nothing start has to be able to do. A service
starts its groups before Service.Run and closes them after it.

# Periodic jobs

Scheduler runs registered jobs on an interval, each fire claimed under a
distributedlock lease:

	scheduler, err := jobs.NewScheduler(ctx, &jobs.SchedulerConfig{}, locker)
	if err != nil {
		return err
	}

	if err = scheduler.Register(jobs.Job{
		Name:     "reconcile-balances",
		Interval: 5 * time.Minute,
		Run:      reconcileBalances,
	}); err != nil {
		return err
	}

	go scheduler.Run()
	defer func() { _ = scheduler.Close(shutdownCtx) }()

Every replica ticks; the first to claim the slot runs the job and the rest skip.
A slot is one interval-long stretch of time counted from the Unix epoch, so
replicas agree on where each begins no matter when they started. A contended
lock is therefore not an error — it is the mechanism working — and is counted
separately as jobs_scheduler_skipped.

# Calendars

A job that belongs at an hour rather than at a frequency sets Schedule instead
of Interval — exactly one of the two, and a job carrying both is rejected at
Register rather than resolved by precedence:

	if err = scheduler.Register(jobs.Job{
		Name:     "compact-audit-log",
		Schedule: jobs.MustCron("0 3 * * *"),
		Run:      compactAuditLog,
	}); err != nil {
		return err
	}

Cron takes a standard five-field crontab expression and the usual descriptors
(@daily, @every 30m). Schedule is an interface with one method, so a schedule
read from a table, one that stops after a date, or one that skips holidays is a
Next away — and any robfig/cron Schedule satisfies it as-is, for a caller that
wants seconds-resolution specs or the non-standard field extensions.

The two shapes differ in more than notation. An interval job's fires are phased
by whenever its replica started, so a fleet reaches each slot at scattered times
and whichever replica gets there first runs it. A calendar job's slot is the fire
time itself, which every replica computes from the same expression, so its fleet
contends at the same instant, give or take clock skew. That puts a requirement
on a Schedule of the caller's own: Next has to give every replica the same
instants. One that answers "an hour from now" gives each its own, and the job
runs once per replica. "@every" passed to Cron is counted from the Unix epoch
for that reason; robfig/cron's own ConstantDelaySchedule is not.

# Which zone a calendar job runs in

Four things can decide it, and the most specific wins. In order: a CRON_TZ= or
TZ= prefix on the expression itself; the location passed to CronIn; the
Scheduler's SchedulerConfig.Timezone; UTC.

	scheduler, err := jobs.NewScheduler(ctx, &jobs.SchedulerConfig{
		Timezone: "America/Chicago",
	}, locker)

	// 03:00 in Chicago, from the config.
	jobs.MustCron("0 3 * * *")
	// 03:00 in Tokyo: the expression said so, and that is more specific.
	jobs.MustCron("CRON_TZ=Asia/Tokyo 0 3 * * *")
	// 03:00 in Tokyo, for a caller that already holds the location.
	jobs.MustCronIn(tokyo, "0 3 * * *")

SchedulerConfig.Timezone is the level a whole service sets once, instead of
prefixing twelve expressions: it reaches every cron schedule registered with
that Scheduler that did not settle the question itself. CronIn is for a caller
holding a *time.Location rather than a name — one loaded once at startup, or a
time.FixedZone, which has no name to write into an expression at all.

This is crontab's own arrangement — a file sets a default, a line overrides it —
and the levels resolve at Register, so one schedule value shared by two
Schedulers reads correctly in both.

UTC at the bottom rather than the host's local time, because the underlying
parser defaults to time.Local and Go builds time.Local from the process's TZ
environment variable. That would make one expression mean different instants on
a laptop and in a container, and let one replica disagree with another about
when 03:00 is, with nothing anywhere saying so. Nothing here reads TZ.

Any zone but UTC costs the two days a year that a local wall-clock time is not a
function of the calendar:

  - On the spring-forward day an hour does not exist, and a job scheduled inside
    it does not run at all that day.
  - On the fall-back day an hour happens twice, and a job scheduled inside it
    runs twice, an hour apart. The lease does not prevent this — they are two
    fire times, and so two slots — so a job that must not run twice a year wants
    UTC.

That is the problem this package spent v8.0 declining to have, and it is worth
being deliberate about which side of it a given job wants. Any zone but UTC also
needs the zoneinfo database at runtime, which scratch and distroless images do
not carry; `import _ "time/tzdata"` in main embeds it. A name that cannot be
loaded fails NewScheduler rather than the first fire.

A schedule reports the zone it will actually be read in — "CRON_TZ=UTC 0 3 * * *"
for an expression that named none — so the jobs.schedule span attribute answers
the question rather than raising it, and what it reports parses back to the same
fire times.

There is no catch-up. Fire times that pass while the process is down, or while
a previous run of the same job is still going, are skipped rather than queued —
the same coalescing the interval path does. RunOnStart is the escape hatch for
work a deploy must not skip. It too runs once for the fleet: once per slot for an
interval job, and once per wait between fire times for a calendar one.

A schedule that will never fire — "0 0 30 2 *" parses cleanly and never comes
true — is rejected at Register, because the alternative is a job nobody notices
never ran.

# Leases and overruns

The lock is on the slot, not on the run. Its key is the job's name and the slot,
and it is not released when the run ends: it is left to lapse, so a replica that
reaches the slot later finds it taken.

LeaseTTL is how long a slot stays claimed, and so has to outlive the last replica
to reach the slot. Left unset it is derived, and is never less than
DefaultLeaseTTL:

  - An interval job's slot can be reached at any point in it, so it is claimed for
    the interval plus a margin for clock skew: the interval again, up to a minute.
    A LeaseTTL shorter than the interval is rejected at Register. One of exactly
    the interval leaves no margin.
  - A calendar job's fire time is reached by every replica at once, so it is
    claimed for the margin alone. A replica held up for longer than that, by a
    suspended host for instance, skips the fire time and logs an error, because by
    then it cannot tell whether another replica ran it.
  - The claim RunOnStart makes for a calendar job is reached whenever a replica
    starts, so it lasts until the next fire time, plus the margin.

A job that fails keeps its slot. No other replica retries it within the slot, and
the next slot is the Scheduler's only retry. A job that cannot wait that long
retries inside its own Run, with the retry package.

Because the lock is not on the run, a run that outlasts its slot can overlap the
next slot's run on another replica. Set Timeout below the interval where that
matters, or hold a distributedlock.ScopedLocker inside Run. An interval or
RunOnStart run that outlasts the claim as well is counted in
jobs_scheduler_leases_expired and logged at error level, because by then a
replica that was late to the slot could have started the same job.

Claims are not free on the postgres locker. Each pins one pooled connection until
it lapses, on the replica that made it:

  - An interval job holds at least one in steady state, and two while its claims
    overlap by the margin. A frequent one holds about LeaseTTL divided by the
    interval, rounded up: a ten-second job on the default lease holds six or
    seven, which is the whole of a default-sized pool.
  - A calendar job holds one for about a minute after each fire time it wins. With
    RunOnStart it also holds one from startup until the next fire time.

A full pool does not look like a failure. The locker waits for a connection, five
seconds by default, and then reports the lock as contended, so the tick is counted
in jobs_scheduler_skipped although no replica may have run the slot. The sign of it
is skips that keep coming while the fleet's jobs_scheduler_runs falls short of one
per slot. Give the locker a database client of its own, sized for this, and set
LeaseTTL on jobs more frequent than a minute.

The postgres locker's claims also end with the process, or when its Locker closes,
so a slot can be run again by another replica after a restart.

Ticks are not queued. A job that overruns fires again as soon as it finishes
rather than accumulating a backlog it can never work off; the overrun is
counted. Overrunning means outlasting the headroom to the next fire, which for
an interval job is the interval and for a calendar job varies with the calendar
— a job at "0 9 * * 1-5" has three days of it on Friday night and one on Monday.

Close waits for running jobs until its context expires, and then cancels theirs.
Neither gives a claimed slot back.

The Scheduler is in-process: a job's function runs on the replica that claimed
the slot. Enqueueing onto messagequeue and letting a Pool execute it is the more
robust arrangement and considerably more machinery; it is also still available,
because a Job.Run that publishes a message is three lines.

# Panics

A panicking handler is contained in both halves. In the Pool it becomes an
ordinary attempt failure wrapping ErrHandlerPanicked, retried like any other and
dead-lettered at the end; in the Scheduler it becomes a failed run wrapping
ErrJobPanicked. The stack is attached to the span, since the goroutine that
would have printed it is the one being rescued.

Uncontained, the Scheduler case is the worse of the two: it would unwind that
job's goroutine and stop that job — and only that job — for the life of the
process, which surfaces months later as "the nightly report stopped arriving"
rather than as a crash now.

# Watching it

Nothing here fails loudly. Both halves swallow errors by design, because there
is no caller to hand them to, so the instruments are how you learn background
work has stopped working. Pass the metrics provider.

For the Pool: jobs_pool_messages_received against jobs_pool_messages_processed
(the gap is what is failing), jobs_pool_attempts_failed,
jobs_pool_messages_dead_lettered and jobs_pool_messages_dropped — alert on
both, each increment is a message nobody handled — jobs_pool_handler_panics,
jobs_pool_dead_letter_failures, jobs_pool_consumer_errors, and the
jobs_pool_in_flight up-down counter. Everything carries a topic attribute.
jobs_pool_consumer_errors counts consumers that stopped and messages that could not
be acknowledged; receives a consumer is retrying are the messagequeue package's
messagequeue.receive_errors.

Three distributions, and the difference between them is the point.
jobs_pool_handler_latency_ms is one attempt, so it says how expensive the
handler is. jobs_pool_message_latency_ms is the whole message including every
retry and the backoff between them, so the gap between the two is what
retrying costs. jobs_pool_queue_wait_ms is how long a consumed message sat
before a worker took it, which is the backpressure signal: a rising p99 there
means Concurrency is too low, well before throughput visibly drops.

Spans cover each message, each attempt within it, and each dead-letter write.
Attempts are nested rather than merged so a slow attempt is attributable to the
attempt, and the dead-letter write is separate because a broker that has gone
down looks exactly like a handler that has, otherwise.

The message span carries a link back to the consume that produced it. A link
rather than a parent: the consumer ends its span as soon as the Pool's handler
returns, which is before the work starts, so a child would outlive its parent
and both durations would be lies. The link says what is true — this was caused
by that — and survives the goroutine hop the worker pool depends on.

For the Scheduler: jobs_scheduler_runs, jobs_scheduler_failures,
jobs_scheduler_skipped, jobs_scheduler_panics, jobs_scheduler_lock_errors,
jobs_scheduler_leases_expired, jobs_scheduler_overruns, and
jobs_scheduler_run_latency_ms, each carrying the job name. Runs and skips
together are the fleet's tick count; runs alone are what actually happened.

A tick is traced whether or not it ran, and carries jobs.slot to say which slot
it was for and jobs.ran to say whether it ran it —
"did this replica decline, or did nobody run it" is the question a missed job
actually raises. A calendar job's tick also carries jobs.schedule, the
expression as written, so the trace answers "when was this supposed to run"
without the reader deriving it from jobs.interval — which on those spans is the
headroom to the next fire rather than a fixed period. The run nests inside the
tick, so a slow job and a slow lock backend are distinguishable; they call for
opposite responses.

# Non-goals

This is not a distributed task queue with its own storage — no job arguments
persisted, no workflow state, no scheduled-for-later. That is Temporal and
River territory. This wraps the transports already here.
*/
package jobs
