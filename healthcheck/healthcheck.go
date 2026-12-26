package healthcheck

import (
	"context"
	stderrors "errors"
	"fmt"
	"maps"
	"slices"
	"sync"
	"time"

	"github.com/primandproper/primitives-go/v3/clock"
	platformerrors "github.com/primandproper/primitives-go/v3/errors"
	"github.com/primandproper/primitives-go/v3/observability"
	"github.com/primandproper/primitives-go/v3/observability/metrics"
	"github.com/primandproper/primitives-go/v3/observability/tracing"
	"github.com/primandproper/primitives-go/v3/panicking"

	"go.opentelemetry.io/otel/attribute"
	"go.opentelemetry.io/otel/metric"
)

// serviceName scopes this package's spans, logger, and instrument names.
const serviceName = "healthcheck"

// Span and log attribute keys.
const (
	componentKey      = "healthcheck.component"
	statusKey         = "healthcheck.status"
	previousStatusKey = "healthcheck.previous_status"
	componentCountKey = "healthcheck.component_count"
	downCountKey      = "healthcheck.components_down"
	panicStackKey     = "healthcheck.panic_stack"
)

// Status represents component health status.
type Status string

const (
	StatusUp   Status = "up"
	StatusDown Status = "down"
)

// ComponentResult is the result of a single component check.
//
// Message is the failure's raw error text, which routinely names internal hosts,
// users and databases. It is for operators: do not serve it to callers you would
// not show a log line to.
type ComponentResult struct {
	Status  Status `json:"status"`
	Message string `json:"message,omitempty"`
}

// Result is the aggregate result of all health checks.
type Result struct {
	Components map[string]ComponentResult `json:"components"`
	Status     Status                     `json:"status"`
}

// Checker performs a health check for a component.
//
// Check must honor its context. A check still running when its timeout expires is
// reported down, and is not started again until it returns, so one that never
// returns leaves its component down for the life of the process.
//
// Name is read once, when the checker is registered.
type Checker interface {
	Name() string
	Check(ctx context.Context) error
}

// Registry holds checkers and runs them.
type Registry interface {
	Register(checker Checker)
	CheckAll(ctx context.Context) *Result
}

var _ Registry = (*CheckerRegistry)(nil)

// CheckerRegistry is the Registry checkers register with, and is what
// NewRegistry returns — a caller that has chosen this registry can depend on
// that choice rather than on the seam.
//
// It remembers what each component reported last time, which is the whole
// difference between a probe endpoint and a signal: the endpoint answers
// whoever asked, once, while a transition between up and down is a thing that
// happened to the service and is worth a log line and a counter increment
// exactly once, no matter how many times the probe repeats the question
// afterwards.
type CheckerRegistry struct {
	o11y observability.Observer

	transitionCounter metrics.Int64Counter
	downGauge         metrics.Int64Gauge

	// last is the status each component reported on the previous run. A
	// component missing from it has not been checked yet, and its first result
	// is reported as a transition — including the ordinary one, so a service
	// says what it found each dependency in at startup rather than only saying
	// something once one of them breaks.
	last map[string]Status

	clock clock.Clock

	// current is the run callers are handed: the one in flight, or the last one
	// to finish until it is minInterval old.
	current *run

	registrations []*registration

	minInterval  time.Duration
	checkTimeout time.Duration

	mu sync.Mutex
}

// NewRegistry returns a Registry that runs the checkers registered with it.
//
// Give it observability. Without it the registry still answers correctly and
// tells nobody: a component that goes down produces a field in a JSON body read
// by whatever polled the probe, and a service flapping in and out of a load
// balancer's rotation leaves no trace in any of the three pillars.
func NewRegistry(opts ...Option) (*CheckerRegistry, error) {
	o := newOptions(opts)

	if o.minInterval < 0 {
		return nil, platformerrors.Newf("healthcheck minimum interval must not be negative, got %s", o.minInterval)
	}

	if o.checkTimeout <= 0 {
		return nil, platformerrors.Newf("healthcheck check timeout must be positive, got %s", o.checkTimeout)
	}

	r := &CheckerRegistry{
		last:         make(map[string]Status),
		o11y:         observability.NewObserver(serviceName, o.logger, o.tracerProvider),
		clock:        clock.NewClock(),
		minInterval:  o.minInterval,
		checkTimeout: o.checkTimeout,
	}

	mp := metrics.EnsureMetricsProvider(o.metricsProvider)

	var err error
	if r.transitionCounter, err = mp.NewInt64Counter(serviceName + "_component_transitions"); err != nil {
		return nil, platformerrors.Wrap(err, "creating healthcheck transition counter")
	}

	// A gauge rather than a counter, because the question an operator asks of
	// it is "how much of this process is broken right now" — and because a
	// process that flaps produces a flat counter and a visibly square wave.
	if r.downGauge, err = mp.NewInt64Gauge(serviceName + "_components_down"); err != nil {
		return nil, platformerrors.Wrap(err, "creating healthcheck down component gauge")
	}

	return r, nil
}

// Register adds a checker to the registry. The next CheckAll includes it, even
// one made while an earlier run's results are still fresh.
func (r *CheckerRegistry) Register(checker Checker) {
	if checker == nil {
		return
	}

	reg := &registration{checker: checker, name: checkerName(checker)}

	r.mu.Lock()
	defer r.mu.Unlock()

	r.registrations = append(r.registrations, reg)
	r.current = nil
}

// checkerName reads a checker's name, falling back to its type for one that
// panics instead of answering. A typed-nil checker does, and it has to appear in
// the results as down rather than take the process with it or go missing.
func checkerName(checker Checker) string {
	var name string

	if err := panicking.Contain(func() error {
		name = checker.Name()

		return nil
	}); err != nil {
		return fmt.Sprintf("%T", checker)
	}

	return name
}

// registration is one registered checker and the call to it in flight, if any.
type registration struct {
	checker  Checker
	inFlight *checkCall
	name     string
	mu       sync.Mutex
}

// checkCall is one call to a checker. err is written before done is closed.
//
// The deadline belongs to the call rather than to whoever is waiting on it.
// Waiters who each brought their own would eventually be there when a call that
// overran came back, and a checker that always overruns would alternate between
// down and up.
type checkCall struct {
	err     error
	expired <-chan struct{}
	done    chan struct{}
	timeout time.Duration
}

// call starts the check, or joins the one still running. Joining is what bounds a
// checker that ignores its context to a single stuck goroutine, rather than one
// more per run.
func (reg *registration) call(ctx context.Context, timeout time.Duration) *checkCall {
	reg.mu.Lock()
	defer reg.mu.Unlock()

	if reg.inFlight != nil {
		return reg.inFlight
	}

	callCtx, cancel := context.WithTimeout(ctx, timeout)
	c := &checkCall{expired: callCtx.Done(), done: make(chan struct{}), timeout: timeout}
	reg.inFlight = c

	go func() {
		// Runs after done is closed, so that a waiter woken by it finds the result.
		defer cancel()

		c.err = panicking.Contain(func() error { return readable(reg.checker.Check(callCtx)) })
		if c.err == nil && callCtx.Err() != nil {
			c.err = c.overran()
		}

		reg.mu.Lock()
		reg.inFlight = nil
		reg.mu.Unlock()

		close(c.done)
	}()

	return c
}

// wait returns what the check found, or that it overran as soon as it has. For a
// call that overran before the waiter arrived, that is immediately.
func (c *checkCall) wait() error {
	select {
	case <-c.done:
		return c.err
	case <-c.expired:
	}

	// expired also closes when the call finishes, after done does.
	select {
	case <-c.done:
		return c.err
	default:
		return c.overran()
	}
}

// overran is the failure of a call that outlived its deadline, whatever it went on
// to answer.
func (c *checkCall) overran() error {
	return platformerrors.Wrapf(context.DeadlineExceeded, "health check did not finish within %s", c.timeout)
}

// readable returns err having read it the ways its later readers will: rendered,
// and unwrapped. A typed-nil error is not nil and panics when read, and this makes
// it do so inside the containment around the check rather than on the goroutine
// that reports the result.
func readable(err error) error {
	if err != nil {
		_ = err.Error()
		_, _ = stderrors.AsType[*panicking.PanicError](err)
	}

	return err
}

// run is one pass over the checkers, shared by every caller that arrives while it
// is in flight or fresh. result and finishedAt are written before done is closed.
type run struct {
	finishedAt    time.Time
	result        *Result
	done          chan struct{}
	registrations []*registration
}

// finished reports whether the run has a result to read.
func (r *run) finished() bool {
	select {
	case <-r.done:
		return true
	default:
		return false
	}
}

// abandoned is the answer for a caller whose context ended before the run did.
// Nothing was learned about any component, and unknown is not up.
func (r *run) abandoned(cause error) *Result {
	result := &Result{
		Status:     StatusDown,
		Components: make(map[string]ComponentResult, len(r.registrations)),
	}

	message := platformerrors.Wrap(cause, "waiting for health checks").Error()
	for _, reg := range r.registrations {
		result.Components[reg.name] = ComponentResult{Status: StatusDown, Message: message}
	}

	return result
}

// CheckAll returns the aggregate result of all registered checkers, running them
// only if the last run is older than the minimum interval. Concurrent calls share
// one run.
//
// Because the run is shared it does not inherit the caller's cancellation: a
// probe that hangs up must not report every dependency down to everyone else.
// Each check is bounded by the registry's timeout instead. A caller whose own
// context ends first stops waiting, and is told every component is down.
func (r *CheckerRegistry) CheckAll(ctx context.Context) *Result {
	current := r.currentRun(ctx)

	if !current.finished() {
		select {
		case <-current.done:
		case <-ctx.Done():
			return current.abandoned(ctx.Err())
		}
	}

	// Copied, because the caller owns what it is given and the original is
	// everybody's.
	return &Result{
		Status:     current.result.Status,
		Components: maps.Clone(current.result.Components),
	}
}

// currentRun returns the run in flight or still fresh, starting one if there is
// neither.
func (r *CheckerRegistry) currentRun(ctx context.Context) *run {
	r.mu.Lock()
	defer r.mu.Unlock()

	if r.current != nil && (!r.current.finished() || r.clock.Since(r.current.finishedAt) < r.minInterval) {
		return r.current
	}

	started := &run{done: make(chan struct{}), registrations: slices.Clone(r.registrations)}
	r.current = started

	go func() {
		started.result = r.execute(context.WithoutCancel(ctx), started.registrations)
		started.finishedAt = r.clock.Now()
		close(started.done)
	}()

	return started
}

// execute runs the checks and reports what they found.
func (r *CheckerRegistry) execute(ctx context.Context, registrations []*registration) *Result {
	ctx, op := r.o11y.Begin(ctx)
	defer op.End()

	outcomes := r.runChecks(ctx, registrations)

	result := &Result{
		Status:     StatusUp,
		Components: make(map[string]ComponentResult, len(outcomes)),
	}

	var down int64

	for i := range outcomes {
		o := &outcomes[i]
		result.Components[o.name] = o.result

		if o.result.Status == StatusDown {
			result.Status = StatusDown
			down++
		}
	}

	op.SpanOnly(componentCountKey, len(outcomes)).
		SpanOnly(downCountKey, down).
		SpanOnly(statusKey, string(result.Status))

	r.downGauge.Record(ctx, down)

	r.reportTransitions(ctx, op, outcomes)

	return result
}

// outcome is one checker's answer, carrying the error the check returned so a
// transition to down can be logged with the reason rather than with the message
// the JSON body already carries.
type outcome struct {
	err      error
	name     string
	previous Status
	result   ComponentResult
}

// runChecks runs the checks concurrently, each under its own timeout, so a
// single slow check bounds only itself instead of serially stalling the probe.
func (r *CheckerRegistry) runChecks(ctx context.Context, registrations []*registration) []outcome {
	outcomes := make([]outcome, len(registrations))

	var wg sync.WaitGroup

	for i, reg := range registrations {
		wg.Go(func() {
			outcomes[i] = r.check(ctx, reg)
		})
	}

	wg.Wait()

	return outcomes
}

// check runs one checker under its own span and timeout, and stops waiting for it
// when the timeout expires whether or not the checker noticed.
func (r *CheckerRegistry) check(ctx context.Context, reg *registration) outcome {
	ctx, op := r.o11y.Begin(ctx)
	defer op.End()

	op.SpanOnly(componentKey, reg.name)

	err := reg.call(ctx, r.checkTimeout).wait()
	if err == nil {
		op.SpanOnly(statusKey, string(StatusUp))

		return outcome{name: reg.name, result: ComponentResult{Status: StatusUp}}
	}

	// Recorded on the span but not logged here. A component that is down stays
	// down across every probe until somebody fixes it, and a line per check
	// buries the moment it broke under thousands of repetitions of the fact
	// that it is still broken. reportTransitions logs the moment instead.
	op.SpanOnly(statusKey, string(StatusDown))
	tracing.AttachErrorToSpan(op.Span(), "health check failed", err)

	return outcome{name: reg.name, err: err, result: ComponentResult{Status: StatusDown, Message: err.Error()}}
}

// reportTransitions logs and counts the components whose status changed since
// the previous run, and only those.
func (r *CheckerRegistry) reportTransitions(ctx context.Context, op observability.Operation, outcomes []outcome) {
	changed := r.recordStatuses(outcomes)

	for i := range changed {
		c := &changed[i]

		logger := op.Logger().
			WithValue(componentKey, c.name).
			WithValue(statusKey, string(c.result.Status))
		if c.previous != "" {
			logger = logger.WithValue(previousStatusKey, string(c.previous))
		}

		if pe, ok := stderrors.AsType[*panicking.PanicError](c.err); ok {
			logger = logger.WithValue(panicStackKey, string(pe.Stack))
		}

		if c.result.Status == StatusDown {
			logger.Error("health check component went down", c.err)
		} else {
			logger.Info("health check component is up")
		}

		r.transitionCounter.Add(ctx, 1, metric.WithAttributes(
			attribute.String(componentKey, c.name),
			attribute.String(statusKey, string(c.result.Status)),
		))
	}
}

// recordStatuses folds this run's outcomes into the remembered ones and returns
// the subset that changed, each carrying the status it changed from.
func (r *CheckerRegistry) recordStatuses(outcomes []outcome) []outcome {
	r.mu.Lock()
	defer r.mu.Unlock()

	var changed []outcome

	for i := range outcomes {
		o := &outcomes[i]

		previous, seen := r.last[o.name]
		if seen && previous == o.result.Status {
			continue
		}

		r.last[o.name] = o.result.Status

		transitioned := *o
		transitioned.previous = previous
		changed = append(changed, transitioned)
	}

	return changed
}

// Check runs registry's checkers, tolerating a nil registry: a caller that was
// given no registry has nothing to check, and nothing to check is up.
//
// It exists so the servers that serve probes from an optional registry neither
// invent that answer separately nor build a real one from inside a handler
// factory that has nowhere to report a construction failure.
func Check(ctx context.Context, registry Registry) *Result {
	if registry == nil {
		return &Result{Status: StatusUp, Components: map[string]ComponentResult{}}
	}

	return registry.CheckAll(ctx)
}
