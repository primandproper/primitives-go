package jobs

import (
	"context"
	stderrors "errors"
	"fmt"
	"maps"
	"slices"
	"sync"
	"time"

	"github.com/primandproper/primitives-go/v3/clock"
	"github.com/primandproper/primitives-go/v3/distributedlock"
	platformerrors "github.com/primandproper/primitives-go/v3/errors"
	"github.com/primandproper/primitives-go/v3/observability"
	"github.com/primandproper/primitives-go/v3/observability/keys"
	"github.com/primandproper/primitives-go/v3/observability/logging"
	"github.com/primandproper/primitives-go/v3/observability/metrics"
	"github.com/primandproper/primitives-go/v3/observability/tracing"
	"github.com/primandproper/primitives-go/v3/panicking"

	"go.opentelemetry.io/otel/attribute"
	"go.opentelemetry.io/otel/metric"
)

const (
	// schedulerServiceName names the Scheduler's spans, logger, and metrics.
	schedulerServiceName = "jobs_scheduler"

	// DefaultLockKeyPrefix namespaces the scheduler's lock keys, so a job named
	// "reconcile" cannot collide with an unrelated lock of the same name.
	DefaultLockKeyPrefix = "jobs.scheduler."
	// DefaultLeaseTTL is the least time a slot stays claimed when neither the
	// job nor the config names a TTL. An interval longer than that is claimed for
	// longer; see Job.LeaseTTL.
	DefaultLeaseTTL = time.Minute
	// DefaultTimezone is the zone cron schedules are read in when nothing else
	// names one. It resolves without the zoneinfo database, which the images
	// this runs in may not carry.
	DefaultTimezone = "UTC"
)

// Observability keys for the Scheduler's spans and log fields.
const (
	jobNameKey     = "jobs.name"
	jobIntervalKey = "jobs.interval"
	jobScheduleKey = "jobs.schedule"
	jobRanKey      = "jobs.ran"
	jobOverranKey  = "jobs.overran_interval"
	jobSlotKey     = "jobs.slot"
)

const (
	// slotSeparator divides a job's name from its slot in a lock key.
	slotSeparator = "@"
	// startSlotSuffix marks the slot of a calendar job's RunOnStart execution.
	startSlotSuffix = "/start"
	// maxLeaseMargin caps the allowance for clock skew in a derived lease.
	maxLeaseMargin = time.Minute
)

// Job is one piece of periodic work. It is registered before the Scheduler runs
// and executed on its own goroutine thereafter.
type Job struct {
	// Run is the work. It is given a context that carries the run's span and is
	// canceled at Timeout, or when Close gives up waiting; a job that ignores
	// it cannot be interrupted.
	Run func(ctx context.Context) error
	// Schedule fires the job on a calendar rather than a stopwatch, for work
	// that belongs at an hour rather than at a frequency. Exactly one of
	// Schedule and Interval must be set.
	//
	//	Schedule: jobs.MustCron("0 3 * * *")
	//
	// The fire time names the slot replicas compete for, so every replica has to
	// compute the same ones. Cron's schedules do. A Schedule of the caller's own
	// whose Next is relative to its argument, such as "an hour from now", gives
	// each replica its own slots and runs the job once per replica.
	//
	// A cron schedule that named no zone of its own takes the Scheduler's
	// SchedulerConfig.Timezone when it is registered, and UTC failing that.
	Schedule Schedule
	// Name identifies the job in telemetry and forms its lock key. It must be
	// unique within a Scheduler and stable across deploys — renaming a job lets
	// an old replica and a new one run it concurrently during a rollout.
	Name string
	// Interval is how often the job fires. The first fire is one interval after
	// Run unless RunOnStart is set. Time is divided into slots of this length
	// counted from the Unix epoch, and the fleet runs the job once in each, so
	// every replica has to agree on it. Exactly one of Interval and Schedule
	// must be set.
	Interval time.Duration
	// Timeout bounds one execution. Zero falls back to the Scheduler's
	// DefaultTimeout, and zero there means no timeout.
	Timeout time.Duration
	// LeaseTTL is how long a slot stays claimed, counted from when a replica
	// takes it. The claim is not released when the run ends, so this is not a
	// bound on the run; it is what stops a replica that reaches the slot later
	// from running the job again.
	//
	// Zero derives it, and never to less than the Scheduler's DefaultLeaseTTL. An
	// interval job's slot is claimed for the interval plus a margin for clock skew
	// (the interval again, up to a minute). A Schedule's fire time is claimed for
	// the margin alone, because replicas reach it together, and the claim
	// RunOnStart makes for the whole wait until the next fire time plus the margin.
	//
	// For an interval job a value shorter than Interval is rejected. For a
	// Schedule it has only to exceed the clock skew between replicas. It bounds
	// the claim RunOnStart makes too, though, and a replica starting after that
	// has lapsed runs the job again.
	LeaseTTL time.Duration
	// RunOnStart fires the job once when the Scheduler starts, instead of
	// waiting a full interval or for the schedule's next fire time. It is once
	// for the fleet, not once per replica: an interval job claims the current
	// slot, and a scheduled one claims the wait until the next fire time, so a
	// replica starting after another has done so does not run it. Useful for
	// work that should not be skipped by a deploy — a six-hour job on a service
	// that deploys every four hours otherwise never runs, and neither does a
	// nightly one on a service that never happens to be up at 03:00.
	RunOnStart bool
}

// validate reports whether the job can be scheduled at all. now anchors the
// check that a schedule has any fire time left in it: an expression like
// "0 0 30 2 *" parses cleanly and never comes true, and the difference between
// rejecting that at startup and accepting it is a job that silently never runs.
func (j *Job) validate(now time.Time) error {
	switch {
	case j.Name == "":
		return platformerrors.Wrap(ErrInvalidJob, "empty job name")
	case j.Run == nil:
		return platformerrors.Wrapf(ErrInvalidJob, "job %q has no function", j.Name)
	case j.Schedule != nil && j.Interval > 0:
		return platformerrors.Wrapf(ErrInvalidJob, "job %q sets both an interval and a schedule", j.Name)
	case j.Schedule == nil && j.Interval <= 0:
		return platformerrors.Wrapf(ErrInvalidJob, "job %q has a non-positive interval", j.Name)
	case j.LeaseTTL > 0 && j.LeaseTTL < j.Interval:
		return platformerrors.Wrapf(ErrInvalidJob, "job %q has a lease TTL of %s, shorter than its interval of %s", j.Name, j.LeaseTTL, j.Interval)
	}

	if j.Schedule != nil && j.Schedule.Next(now).IsZero() {
		return platformerrors.Wrapf(ErrInvalidJob, "job %q has a schedule that will never fire", j.Name)
	}

	return nil
}

// Scheduler runs registered jobs on an interval or on a calendar, each fire
// claimed under a distributed lock so that at most one replica runs a given job
// per slot. A slot is one fire time of a Schedule, or one Interval-long stretch
// counted from the Unix epoch.
//
// The claim is on the slot and not on the run. It is kept when the run ends,
// whether the job succeeded or failed, and lapses on its own after the lease. So
// a slot is run at most once, a failed slot is not retried by another replica,
// and a run that outlasts its slot can overlap the next slot's run elsewhere.
type Scheduler struct {
	locker distributedlock.Locker
	clock  clock.Clock
	o11y   observability.Observer

	// location is cfg.Timezone resolved once, and is handed to the schedules of
	// registered jobs that did not settle their own zone.
	location *time.Location

	jobs map[string]*Job

	// runCtx is the root of every run's context. Close cancels it.
	runCtx     context.Context
	cancelRuns context.CancelFunc

	stop chan struct{}
	done chan struct{}

	runCounter          metrics.Int64Counter
	failureCounter      metrics.Int64Counter
	skippedCounter      metrics.Int64Counter
	panicCounter        metrics.Int64Counter
	lockErrCounter      metrics.Int64Counter
	leaseExpiredCounter metrics.Int64Counter
	overrunCounter      metrics.Int64Counter
	latencyHist         metrics.Float64Histogram

	// What the options wrote, kept only until the observer is built from it.
	// Read s.o11y.Logger() for the logger this scheduler actually uses; this one
	// may be nil, because supplying none is how a caller asks for no logging.
	logger          logging.Logger
	tracerProvider  tracing.Provider
	metricsProvider metrics.Provider

	cfg SchedulerConfig

	wg       sync.WaitGroup
	mu       sync.Mutex
	stopOnce sync.Once
	running  bool
}

// NewScheduler builds a Scheduler. It registers no jobs and starts nothing;
// call Register then Run.
//
// The locker is required rather than optional, because the difference between a
// job running once across the fleet and once per replica is invisible until
// something double-charges a customer. Single-replica deployments and tests
// pass distributedlock/memory, which is a real lock within one process;
// distributedlock/noop opts out entirely and lets every replica run every job.
//
// ctx is used to validate the config and is not retained — Run takes its own.
func NewScheduler(ctx context.Context, cfg *SchedulerConfig, locker distributedlock.Locker, opts ...SchedulerOption) (*Scheduler, error) {
	if cfg == nil {
		return nil, platformerrors.New("nil job scheduler config provided")
	}
	if locker == nil {
		return nil, ErrNilLocker
	}

	// The Scheduler keeps the defaulted copy; the caller's config is never
	// written.
	s := &Scheduler{
		cfg:    cfg.WithDefaults(),
		locker: locker,
		clock:  clock.NewClock(),
		jobs:   map[string]*Job{},
		stop:   make(chan struct{}),
		done:   make(chan struct{}),
	}
	for _, opt := range opts {
		if opt != nil {
			opt(s)
		}
	}

	if err := s.cfg.ValidateWithContext(ctx); err != nil {
		return nil, platformerrors.Wrap(err, "validating job scheduler config")
	}

	// Resolved here rather than at the first fire, because a zone name the
	// runtime cannot load is a deployment problem — usually an image without
	// the zoneinfo database — and startup is when that is still cheap to fix.
	location, locErr := time.LoadLocation(s.cfg.Timezone)
	if locErr != nil {
		return nil, platformerrors.Wrapf(locErr, "loading job scheduler timezone %q", s.cfg.Timezone)
	}
	s.location = location

	s.o11y = observability.NewObserver(schedulerServiceName, s.logger, s.tracerProvider)

	if err := s.buildInstruments(); err != nil {
		return nil, err
	}

	s.runCtx, s.cancelRuns = context.WithCancel(context.Background())

	return s, nil
}

// buildInstruments creates the Scheduler's metrics up front, so a misconfigured
// meter fails the constructor rather than the first tick.
func (s *Scheduler) buildInstruments() error {
	mp := metrics.EnsureMetricsProvider(s.metricsProvider)

	var err error
	if s.runCounter, err = mp.NewInt64Counter(fmt.Sprintf("%s_runs", schedulerServiceName)); err != nil {
		return platformerrors.Wrap(err, "creating runs counter")
	}
	if s.failureCounter, err = mp.NewInt64Counter(fmt.Sprintf("%s_failures", schedulerServiceName)); err != nil {
		return platformerrors.Wrap(err, "creating failures counter")
	}
	if s.skippedCounter, err = mp.NewInt64Counter(fmt.Sprintf("%s_skipped", schedulerServiceName)); err != nil {
		return platformerrors.Wrap(err, "creating skipped counter")
	}
	if s.panicCounter, err = mp.NewInt64Counter(fmt.Sprintf("%s_panics", schedulerServiceName)); err != nil {
		return platformerrors.Wrap(err, "creating panics counter")
	}
	if s.lockErrCounter, err = mp.NewInt64Counter(fmt.Sprintf("%s_lock_errors", schedulerServiceName)); err != nil {
		return platformerrors.Wrap(err, "creating lock errors counter")
	}
	if s.leaseExpiredCounter, err = mp.NewInt64Counter(fmt.Sprintf("%s_leases_expired", schedulerServiceName)); err != nil {
		return platformerrors.Wrap(err, "creating leases expired counter")
	}
	if s.overrunCounter, err = mp.NewInt64Counter(fmt.Sprintf("%s_overruns", schedulerServiceName)); err != nil {
		return platformerrors.Wrap(err, "creating overruns counter")
	}
	if s.latencyHist, err = mp.NewFloat64Histogram(fmt.Sprintf("%s_run_latency_ms", schedulerServiceName)); err != nil {
		return platformerrors.Wrap(err, "creating run latency histogram")
	}

	return nil
}

// Register adds jobs to the Scheduler. It must be called before Run, and
// rejects the whole batch if any job is invalid or duplicates a name already
// registered — a partially applied schedule is harder to reason about than a
// rejected one.
func (s *Scheduler) Register(jobs ...Job) error {
	s.mu.Lock()
	defer s.mu.Unlock()

	if s.running {
		return ErrSchedulerRunning
	}

	now := s.clock.Now()

	// Staged rather than applied in place, so a batch containing one bad job
	// leaves the schedule exactly as it was.
	staged := make(map[string]*Job, len(jobs))
	for i := range jobs {
		// Copied out of the variadic slice, which the caller still owns and may
		// go on to mutate.
		job := jobs[i]

		// The last chance to settle a cron schedule's zone, and the reason the
		// copy above matters: the caller's Job is left as they wrote it, and
		// one Schedule value may be registered with two Schedulers configured
		// for different zones without either seeing the other's.
		if schedule, ok := job.Schedule.(cronSchedule); ok {
			job.Schedule = schedule.relocate(s.location, false)
		}

		if err := job.validate(now); err != nil {
			return err
		}

		if _, taken := s.jobs[job.Name]; taken {
			return platformerrors.Wrapf(ErrDuplicateJob, "job %q", job.Name)
		}
		if _, taken := staged[job.Name]; taken {
			return platformerrors.Wrapf(ErrDuplicateJob, "job %q", job.Name)
		}

		staged[job.Name] = &job
	}

	maps.Copy(s.jobs, staged)

	return nil
}

// Run starts a goroutine per registered job and blocks until Close.
//
// Like Pool.Run it takes no context: a scheduler tied to a request- or
// server-scoped context stops mid-job when that context is canceled, and the
// slot it was working on stays claimed. The owner ends it explicitly with Close.
//
// A Scheduler runs once. Run returns at once if the Scheduler has already run or
// been shut down.
func (s *Scheduler) Run() {
	s.mu.Lock()
	if s.running {
		s.mu.Unlock()

		return
	}

	defer close(s.done)

	s.running = true
	scheduled := slices.Collect(maps.Values(s.jobs))
	s.mu.Unlock()

	s.wg.Add(len(scheduled))
	for _, job := range scheduled {
		go s.runJob(s.runCtx, job)
	}

	s.o11y.Logger().WithValue("job_count", len(scheduled)).Info("job scheduler started")

	<-s.stop
	s.wg.Wait()
}

// Close stops the Scheduler, waits for the in-flight runs to finish, and
// returns. Safe to call more than once, and only meaningful after Run — there
// is nothing to stop before it, so Close would wait out its whole context.
// Shutdown is the one to call when Run may never have been.
//
// If ctx expires first, the context of every running job is canceled and the
// error is returned — but the goroutines are not waited on, so a job that
// ignores its context may still be running when Close returns.
//
// Slots already claimed stay claimed, so a replica shutting down does not hand
// its finished work to the next one. Close the Locker after the Scheduler.
func (s *Scheduler) Close(ctx context.Context) error {
	_, op := s.o11y.Begin(ctx)
	defer op.End()

	s.stopOnce.Do(func() { close(s.stop) })

	select {
	case <-s.done:
		s.cancelRuns()

		return nil
	case <-ctx.Done():
		s.cancelRuns()

		return op.Error(ctx.Err(), "waiting for job scheduler to stop")
	}
}

// Shutdown is Close under the name a do container calls, for a Scheduler that may
// never have been run. Such a Scheduler has nothing to stop, so Shutdown returns
// at once, and a later Run does nothing.
func (s *Scheduler) Shutdown(ctx context.Context) error {
	s.mu.Lock()
	neverRan := !s.running
	if neverRan {
		// Claimed, so that a Run after this finds nothing to do.
		s.running = true
		s.cancelRuns()
		close(s.done)
	}
	s.mu.Unlock()

	if neverRan {
		return nil
	}

	return s.Close(ctx)
}

// runJob owns one job's cadence for the life of the Scheduler, on a ticker or
// on a calendar depending on how the job was registered.
func (s *Scheduler) runJob(ctx context.Context, job *Job) {
	defer s.wg.Done()

	if job.Schedule != nil {
		s.runScheduled(ctx, job)

		return
	}

	s.runPeriodic(ctx, job)
}

// runPeriodic owns one interval job's cadence: a fire every interval, phased by
// when the Scheduler started.
//
// Each fire is planned from the previous plan rather than read off a ticker, and
// is claimed under the slot it was planned for. A replica whose phase sits next
// to a slot boundary would otherwise land on either side of it from one tick to
// the next, missing one slot and doubling up on another.
//
// Fires are not queued. A job that overruns its interval fires again as soon as
// it finishes, once, rather than accumulating a backlog it can never work off —
// which is the behavior a periodic job wants and the reason overruns are counted
// rather than compensated for.
func (s *Scheduler) runPeriodic(ctx context.Context, job *Job) {
	// Taken before the RunOnStart execution rather than after it, so the first
	// interval is measured from the Scheduler starting rather than from whenever
	// that execution happened to finish. Round strips the monotonic reading:
	// slots are wall-clock time, and the plan has to follow that clock.
	planned := s.clock.Now().Round(0)
	ttl := s.leaseTTL(job, intervalSlot(planned, job.Interval))

	if job.RunOnStart && !s.startTick(ctx, job, intervalSlot(planned, job.Interval)) {
		return
	}

	for {
		planned = nextFire(planned, s.clock.Now(), job.Interval)

		if !s.waitUntil(planned.Sub(s.clock.Now())) {
			return
		}

		at := planned
		if now := s.clock.Now(); now.Sub(slotStart(planned, job.Interval)) >= ttl {
			// Too late for the planned slot: a claim another replica made on it
			// may have lapsed already, and taking it would run it twice.
			at = now
		}

		s.tick(ctx, job, intervalSlot(at, job.Interval))
	}
}

// slot is one stretch of a job's schedule, which the fleet runs the job once in.
type slot struct {
	// name identifies the slot in a lock key.
	name string
	// window is how long the job has before it is next due, or zero if it never
	// is again. A run that outlasts it has overrun.
	window time.Duration
	// instant says replicas reach the slot together, give or take clock skew, and
	// that one arriving later passes it by. True of a Schedule's fire times. The
	// other slots are reached at any point in their window.
	instant bool
}

// intervalSlot returns the interval-long slot t falls in.
func intervalSlot(t time.Time, interval time.Duration) slot {
	return slot{name: slotName(slotStart(t, interval)), window: interval}
}

// nextFire returns the fire that follows previous, keeping its phase. When more
// than one has passed it is the latest of them, so the ones before it are
// skipped rather than queued.
func nextFire(previous, now time.Time, interval time.Duration) time.Time {
	next := previous.Add(interval)

	if behind := now.Sub(next); behind > 0 {
		return next.Add(behind.Truncate(interval))
	}

	// Further ahead than the plan can put it means the clock was set back. Left
	// alone the job would wait for the clock to catch up.
	if ahead := next.Sub(now); ahead/2 > interval {
		return next.Add(-ahead.Truncate(interval))
	}

	return next
}

// slotStart returns the start of the interval-long slot t falls in, counted from
// the Unix epoch. time.Time.Truncate counts from year one instead, which puts
// the boundaries somewhere else for an interval that does not divide a day.
func slotStart(t time.Time, interval time.Duration) time.Time {
	nanos := t.UnixNano()

	return time.Unix(0, nanos-nanos%int64(interval))
}

// slotName renders the instant that identifies a slot for use in a lock key. It
// is in UTC, so replicas in different zones spell it the same way.
func slotName(t time.Time) string {
	return t.UTC().Format(time.RFC3339Nano)
}

// runScheduled owns one calendar job's goroutine.
//
// The next fire time is recomputed from the clock after every run rather than
// accumulated, so fire times that passed while a run was in progress are
// skipped rather than queued — the same coalescing the interval path does, and
// the reason a job that outruns its schedule is counted as an
// overrun instead of being compensated for.
func (s *Scheduler) runScheduled(ctx context.Context, job *Job) {
	if job.RunOnStart {
		now := s.clock.Now()

		// Claimed under the fire it precedes, which is what replicas starting at
		// different times agree on, and marked so as not to consume that fire.
		start := slot{name: slotName(job.Schedule.Next(now)) + startSlotSuffix, window: job.window(now)}
		if !s.startTick(ctx, job, start) {
			return
		}
	}

	for {
		now := s.clock.Now()

		next := job.Schedule.Next(now)
		if next.IsZero() {
			// Register rejects a schedule that is already exhausted, so this is
			// a caller's Schedule retiring itself mid-flight. There is nothing
			// left to wait for and the goroutine has to end somewhere; it is
			// logged because the job going quiet is otherwise indistinguishable
			// from the job never being due.
			s.o11y.Logger().WithValue(jobNameKey, job.Name).
				WithValue(jobScheduleKey, describeSchedule(job.Schedule)).
				Error("job will not fire again and is no longer scheduled", nil)

			return
		}

		if !s.waitUntil(next.Sub(now)) {
			return
		}

		fire := slot{name: slotName(next), window: job.window(next), instant: true}

		if late := s.clock.Since(next); late >= s.leaseTTL(job, fire) {
			// A claim another replica made on this fire time may have lapsed
			// already, and taking it would run it twice. Logged because if no
			// other replica was up, nobody runs it.
			s.skippedCounter.Add(ctx, 1, metric.WithAttributes(attribute.String(jobNameKey, job.Name)))
			s.o11y.Logger().WithValue(jobNameKey, job.Name).
				WithValue(jobSlotKey, fire.name).
				WithValue("late", late).
				Error("reached a fire time too late to claim it safely, skipping it", nil)

			continue
		}

		s.tick(ctx, job, fire)
	}
}

// startTick performs the RunOnStart execution and reports whether the job
// should carry on. Guarded, so a Scheduler that was closed before its
// goroutines were scheduled does not fire a round of jobs on its way out.
func (s *Scheduler) startTick(ctx context.Context, job *Job, sl slot) bool {
	select {
	case <-s.stop:
		return false
	default:
		s.tick(ctx, job, sl)

		return true
	}
}

// waitUntil blocks for d, and reports whether the wait finished rather than
// being cut short by the Scheduler stopping.
//
// A one-shot ticker rather than a timer, because clock.Clock exposes NewTicker
// and not NewTimer: taking a single tick costs one receive and keeps both kinds
// of job waiting on the seam a test injects a clock through.
func (s *Scheduler) waitUntil(d time.Duration) bool {
	if d <= 0 {
		// Already due: an interval job that overran, or a caller's Schedule
		// whose Next did not answer with a time in the future. NewTicker panics
		// on a duration that is not positive. Stop is checked, so a job whose
		// execution outlasted the stop signal does not start another one.
		select {
		case <-s.stop:
			return false
		default:
			return true
		}
	}

	ticker := s.clock.NewTicker(d)
	defer ticker.Stop()

	select {
	case <-s.stop:
		return false
	case <-ticker.Chan():
	}

	// Rechecked because select picks at random when both are ready.
	select {
	case <-s.stop:
		return false
	default:
		return true
	}
}

// window is how long a calendar job has from t before it is next due. A run
// that outlasts it has overrun — the interval path's equivalent is simply the
// interval, but a calendar's headroom is not constant: a job at "0 9 * * 1-5"
// has three days of it on Friday night and one on Monday.
//
// Zero means there is no next fire to be late for, and suppresses the check.
func (j *Job) window(t time.Time) time.Duration {
	next := j.Schedule.Next(t)
	if next.IsZero() {
		return 0
	}

	return next.Sub(t)
}

// leaseTTL is how long a slot stays claimed: the job's own LeaseTTL, or else long
// enough that no replica can reach the slot after the claim has lapsed, and never
// less than the Scheduler's DefaultLeaseTTL.
//
// It is kept as short as that allows because a claim is not free. On the postgres
// locker each outstanding one occupies a connection.
func (s *Scheduler) leaseTTL(job *Job, sl slot) time.Duration {
	if job.LeaseTTL > 0 {
		return job.LeaseTTL
	}

	lease := min(sl.window, maxLeaseMargin)
	if !sl.instant {
		lease += sl.window
	}

	return max(s.cfg.DefaultLeaseTTL.Duration(), lease)
}

// acquire claims key, without a fencing token where the locker offers that: the
// Scheduler has no use for one, every slot is a new key, and the redis locker
// keeps a counter for good for each key it has fenced.
func (s *Scheduler) acquire(ctx context.Context, key string, ttl time.Duration) (distributedlock.Lock, error) {
	if unfenced, ok := s.locker.(distributedlock.UnfencedLocker); ok {
		return unfenced.AcquireUnfenced(ctx, key, ttl)
	}

	return s.locker.Acquire(ctx, key, ttl)
}

// tick claims one slot and, if that succeeds, runs the job for it.
//
// The Locker is used directly rather than distributedlock.ScopedLocker because a
// claim outlives the run, which is the one thing a ScopedLocker exists to
// prevent.
//
// A contended lock is not an error. It means a replica has already run this
// slot, or is running it, which is the whole point — the tick is skipped and
// counted.
func (s *Scheduler) tick(ctx context.Context, job *Job, sl slot) {
	key := s.cfg.LockKeyPrefix + job.Name + slotSeparator + sl.name
	ttl := s.leaseTTL(job, sl)

	ctx, op := s.o11y.BeginCustom(ctx, "scheduled_job")
	defer op.End()

	op.SetValues(map[string]any{
		jobNameKey:      job.Name,
		jobIntervalKey:  sl.window,
		jobSlotKey:      sl.name,
		keys.LockKeyKey: key,
		keys.LockTTLKey: ttl,
	})

	if job.Schedule != nil {
		// The expression as written, so a trace answers "when is this supposed
		// to run" without the reader deriving it from the gap to the next fire.
		op.Set(jobScheduleKey, describeSchedule(job.Schedule))
	}

	attrs := metric.WithAttributes(attribute.String(jobNameKey, job.Name))

	lock, err := s.acquire(ctx, key, ttl)
	if err != nil {
		if stderrors.Is(err, distributedlock.ErrLockNotAcquired) {
			s.skippedCounter.Add(ctx, 1, attrs)
			op.Set(jobRanKey, false)

			return
		}

		s.lockErrCounter.Add(ctx, 1, attrs)
		op.Acknowledge(err, "claiming slot %s of job %q", sl.name, job.Name)

		return
	}

	op.Set(jobRanKey, true)

	//nolint:contextcheck // The release happens long after this tick, on purpose outside its context and its trace.
	s.releaseWhenLapsed(lock, ttl, job, attrs)

	claimed := s.clock.Now()

	s.execute(ctx, op, job, attrs, sl.window)

	// An instant slot is exempt: a replica that reaches one after the claim could
	// have lapsed leaves it alone, so there the claim need not outlast the run.
	if held := s.clock.Since(claimed); held > ttl && !sl.instant {
		// The claim lapsed while the job was still running, so a replica that was
		// late to this slot could have taken it as well.
		s.leaseExpiredCounter.Add(ctx, 1, attrs)
		op.Acknowledge(distributedlock.ErrLockNotHeld, "job %q ran for %s and outlived its %s claim on the slot: it may have run twice", job.Name, held, ttl)
	}
}

// releaseWhenLapsed gives the lock handle back once its TTL has passed, and not
// before: until then the claim is what keeps the slot from being run again. It
// takes over the handle, which the caller must not use afterwards.
//
// A backend that expires keys itself has nothing left to release by then and
// says ErrLockNotHeld. The postgres locker's TTL is advisory, though: without
// this its lock, and the pooled connection pinned under it, would be kept until
// the Locker closed.
//
// This is a runtime timer rather than one of s.clock's tickers because it
// follows the lock backend's expiry, which an injected clock does not move.
func (s *Scheduler) releaseWhenLapsed(lock distributedlock.Lock, ttl time.Duration, job *Job, attrs metric.MeasurementOption) {
	time.AfterFunc(ttl, func() {
		// Not runCtx, which Close cancels: the connection has to come back anyway.
		ctx, op := s.o11y.BeginCustom(context.Background(), "release_lapsed_claim")
		defer op.End()

		op.Set(jobNameKey, job.Name)

		if err := lock.Release(ctx); err != nil && !stderrors.Is(err, distributedlock.ErrLockNotHeld) {
			s.lockErrCounter.Add(ctx, 1, attrs)
			op.Acknowledge(err, "releasing lapsed claim for job %q", job.Name)
		}
	})
}

// execute runs the job once and records the outcome. A failure is not retried
// here or on another replica, because the slot stays claimed: the next slot is
// the Scheduler's only retry, and a job that cannot wait for it retries inside
// its own Run.
//
// The run gets a span of its own, nested inside the tick's. The tick span
// covers claiming the slot as well, so without this split a job that is slow and a
// lock backend that is slow look identical on a trace — and they call for
// opposite responses.
func (s *Scheduler) execute(ctx context.Context, op observability.Operation, job *Job, attrs metric.MeasurementOption, window time.Duration) {
	s.runCounter.Add(ctx, 1, attrs)

	runCtx, runOp := s.o11y.BeginCustom(ctx, "run_job")
	runOp.Set(jobNameKey, job.Name)

	startTime := s.clock.Now()

	err := s.invoke(runCtx, runOp, job, attrs)

	runOp.End()

	elapsed := s.clock.Since(startTime)
	s.latencyHist.Record(ctx, float64(elapsed.Milliseconds()), attrs)

	if window > 0 && elapsed > window {
		s.overrunCounter.Add(ctx, 1, attrs)
		op.Set(jobOverranKey, true).Logger().
			WithValue("elapsed", elapsed).Info("job outran its interval")
	}

	if err != nil {
		s.failureCounter.Add(ctx, 1, attrs)
		op.Acknowledge(err, "running job %q", job.Name)
	}
}

// invoke runs the job's function once, containing a panic. Left uncontained a
// panic would unwind runJob's goroutine and stop that job permanently, while
// every other job kept ticking — a failure that looks like "the nightly report
// stopped arriving" months later rather than a crash now.
func (s *Scheduler) invoke(ctx context.Context, op observability.Operation, job *Job, attrs metric.MeasurementOption) (err error) {
	defer func() {
		err = containedPanic(ctx, op, err, s.panicCounter, attrs, ErrJobPanicked)
	}()

	timeout := job.Timeout
	if timeout <= 0 {
		timeout = s.cfg.DefaultTimeout.Duration()
	}

	if timeout > 0 {
		var cancel context.CancelFunc
		ctx, cancel = context.WithTimeout(ctx, timeout)
		defer cancel()
	}

	return panicking.Contain(func() error { return job.Run(ctx) })
}
