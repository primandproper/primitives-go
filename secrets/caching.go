package secrets

import (
	"context"
	stderrors "errors"
	"fmt"
	"maps"
	"slices"
	"sync"
	"time"

	"github.com/primandproper/primitives-go/v3/clock"
	"github.com/primandproper/primitives-go/v3/errors"
	"github.com/primandproper/primitives-go/v3/internal/teardown"
	"github.com/primandproper/primitives-go/v3/observability"
	"github.com/primandproper/primitives-go/v3/observability/keys"
	"github.com/primandproper/primitives-go/v3/observability/metrics"
	"github.com/primandproper/primitives-go/v3/panicking"
	"github.com/primandproper/primitives-go/v3/retry"

	"golang.org/x/sync/singleflight"
)

const (
	cachingSourceName = "caching_secret_source"

	// DefaultNegativeTTL is how long a caching source remembers that a secret
	// does not exist, unless WithNegativeTTL says otherwise.
	DefaultNegativeTTL = 30 * time.Second

	// DefaultFetchTimeout bounds one call to the wrapped source, unless
	// WithFetchTimeout says otherwise.
	DefaultFetchTimeout = 10 * time.Second

	// idleTTLs is how many TTLs an entry may go unread before it is dropped.
	idleTTLs = 3
)

var (
	// ErrInvalidCacheTTL indicates NewCachingSource was given a non-positive
	// TTL. There is no "cache forever" setting on purpose: an entry that never
	// expires is read-once-hold-forever with extra steps, which is the pattern
	// this decorator exists to replace.
	ErrInvalidCacheTTL = errors.New("caching secret source: ttl must be positive")

	// ErrInvalidRefreshInterval indicates a refresh interval that cannot beat
	// the TTL it was paired with, so the refresh could never fire before the
	// entry it was meant to keep warm had already expired.
	ErrInvalidRefreshInterval = errors.New("caching secret source: refresh interval must be shorter than the ttl")

	// ErrInvalidNegativeTTL indicates WithNegativeTTL was given a negative
	// duration. Zero is valid, and turns the caching of absence off.
	ErrInvalidNegativeTTL = errors.New("caching secret source: negative ttl must not be below zero")

	// ErrInvalidFetchTimeout indicates WithFetchTimeout was given a
	// non-positive duration. There is no "wait forever" setting: every read of
	// a name shares one fetch, so a fetch that never ends takes the name with
	// it.
	ErrInvalidFetchTimeout = errors.New("caching secret source: fetch timeout must be positive")

	// ErrCachingSourceClosed is returned by a read that needs the wrapped
	// source after Close or Shutdown has been called.
	ErrCachingSourceClosed = errors.New("caching secret source: closed")

	// errRefreshStoppedByClose is the cause the refresh logs when Close, rather
	// than the context it was given, is what stopped it.
	errRefreshStoppedByClose = errors.New("the source was closed")
)

// ChangeFunc is a rotation hook: the callback OnChange registers, called with
// the value a secret used to have and the value it has now.
//
// It runs on its own goroutine, so a slow hook delays neither the refresh that
// observed the change nor any caller reading a secret. A panic is contained and
// logged rather than taking the process down with it.
type ChangeFunc func(oldValue, newValue string)

// CachingSource is what NewCachingSource returns: a SecretSource that answers
// from memory, plus the one thing caching makes possible that fetch-per-call
// does not — being told when a value changed.
//
// It is a distinct interface rather than an addition to SecretSource because
// only a source that re-reads has anything to report. A provider that fetches
// on every call has no "before" to compare against, and widening the interface
// every implementation satisfies would oblige each of them to grow a method
// that could only ever be a stub.
type CachingSource interface {
	SecretSource

	// OnChange registers fn to be called when this source observes name's value
	// change, and returns a function that unregisters it. Registering the same
	// name twice registers two hooks; both fire.
	//
	// A change is observed by re-reading, so hooks fire for the secrets this
	// source holds — a name that has never been read has nothing to compare
	// against and no entry for the refresh to visit, so its hooks stay silent
	// until the first read of it. Callers wiring a hook for a secret they have
	// not read yet should read it once, which is what a boot-time resolution
	// does anyway. A name with a hook registered is held, and refreshed, however
	// long it goes unread.
	OnChange(name string, fn ChangeFunc) (cancel func())
}

var _ CachingSource = (*TTLCachingSource)(nil)

// cachedSecret is one held answer: a value, or the fact that there is none.
// fetchedAt is when the backend last answered for it, which is both what the
// TTL is measured from and what the staleness gauge reports. lastRead is when a
// caller last asked for it, which a refresh does not count as.
type cachedSecret struct {
	fetchedAt time.Time
	lastRead  time.Time
	value     string
	absent    bool
}

// TTLCachingSource is the CachingSource that holds each secret for a TTL and
// refreshes it in the background. It is exported, and returned by
// NewCachingSource, so a caller can depend on the source it built rather than on
// the CachingSource seam.
type TTLCachingSource struct {
	o11y                  observability.Observer
	clock                 clock.Clock
	source                SecretSource
	hitCounter            metrics.Int64Counter
	missCounter           metrics.Int64Counter
	refreshCounter        metrics.Int64Counter
	refreshFailureCounter metrics.Int64Counter
	rotationCounter       metrics.Int64Counter
	staleReadCounter      metrics.Int64Counter
	stalenessGauge        metrics.Float64Gauge
	// flight collapses concurrent resolutions of one name, so a cold-key
	// stampede costs one backend call rather than one per caller.
	flight singleflight.Group
	// jitter spreads a fleet's refreshes apart, and only ever shortens the
	// interval. retry.Equal is what gives it that property: a wait that could
	// land *after* its configured interval could land after the TTL too, and
	// the interval-shorter-than-TTL check at construction would then be
	// promising something the scheduling does not deliver.
	jitter      retry.Jitter
	stopRefresh context.CancelCauseFunc
	refreshDone chan struct{}
	entries     map[string]cachedSecret
	hooks       map[string]map[uint64]ChangeFunc
	lastSweep   time.Time
	closing     teardown.Once
	// calls counts the calls to the wrapped source that have not returned, so
	// Close can wait for them. callsMu orders a call starting against closed
	// being set, so none starts once Close has begun waiting.
	calls        sync.WaitGroup
	ttl          time.Duration
	negativeTTL  time.Duration
	fetchTimeout time.Duration
	nextHookID   uint64
	callsMu      sync.Mutex
	// entriesMu may be held while hooksMu is taken, never the reverse.
	entriesMu sync.Mutex
	hooksMu   sync.RWMutex
	closed    bool
}

// NewCachingSource wraps source in a read-through cache whose entries live for
// ttl, so repeated reads of a secret cost one backend round-trip per TTL
// instead of one per call.
//
// It exists because the alternative callers reach for is worse. A GetSecret
// against GCP or SSM is a network call, which pushes every caller toward
// resolving at boot and holding the value for the life of the process — and
// that is precisely the shape that turns a key rotation into an outage, since
// nothing in the process can react to the backend's value changing. A TTL is
// the smallest thing that fixes both halves: the round-trip is amortized, and
// the value is re-read often enough that a rotation is noticed.
//
// Pair it with WithRefresh to keep entries warm in the background, and with
// OnChange to be told when a re-read sees a new value. Refresh is what moves
// the round-trip off the hot path entirely; OnChange is what lets a caller
// re-derive whatever it built out of the old value — a signing keyring, a
// database credential, an SDK client — without a restart.
//
// The TTL must be positive. Close closes the wrapped source, so a caller closes
// what this returns and nothing else.
//
// # What is and is not cached
//
// A secret the backend reports as absent is remembered as absent for the
// negative TTL, 30 seconds unless WithNegativeTTL changes it, so a name whose
// normal state is not to exist does not cost a backend call per read. A secret
// created after this source started is visible within that interval. A re-read
// that comes back ErrSecretNotFound drops whatever was held — an affirmative "no
// such secret" is an answer, not a failed lookup, and a deleted secret must stop
// being served.
//
// Every other backend failure is treated as a failure to reach an answer, not
// as an answer. A read whose fetch fails is served the held value if there is
// one, counted as a stale read, and reported on the staleness gauge; a
// background refresh that fails leaves the entry alone and logs. Old secret
// beats no secret for every purpose except revocation, and revocation outlives
// any TTL a process could pick anyway.
//
// A call to the wrapped source that has not answered within the fetch timeout,
// 10 seconds unless WithFetchTimeout changes it, is one of those failures. The
// next read of that name calls the backend again.
//
// A value nobody has read for three times the TTL is forgotten: it is no longer
// refreshed, and no longer there to fall back on when the backend fails. The
// exception is a name with an OnChange hook, which is held until the hook is
// cancelled, because the hook is waiting to hear about it.
func NewCachingSource(source SecretSource, ttl time.Duration, opts ...Option) (*TTLCachingSource, error) {
	if source == nil {
		return nil, errors.New("caching secret source: source is required")
	}
	if ttl <= 0 {
		return nil, errors.Wrapf(ErrInvalidCacheTTL, "ttl %s", ttl)
	}

	o := newOptions(opts)

	// Rejected here rather than clamped, because both readings of a too-long
	// interval are wrong to guess at: the operator meant a shorter refresh, or
	// they meant a longer TTL, and silently picking one hides which.
	if o.refreshInterval > 0 && o.refreshInterval >= ttl {
		return nil, errors.Wrapf(ErrInvalidRefreshInterval, "refresh interval %s, ttl %s", o.refreshInterval, ttl)
	}

	if o.negativeTTL < 0 {
		return nil, errors.Wrapf(ErrInvalidNegativeTTL, "negative ttl %s", o.negativeTTL)
	}

	if o.fetchTimeout <= 0 {
		return nil, errors.Wrapf(ErrInvalidFetchTimeout, "fetch timeout %s", o.fetchTimeout)
	}

	c := &TTLCachingSource{
		o11y:         observability.NewObserver(cachingSourceName, o.logger, o.tracerProvider),
		clock:        clock.NewClock(),
		jitter:       retry.Equal(o.rand),
		source:       source,
		entries:      make(map[string]cachedSecret),
		hooks:        make(map[string]map[uint64]ChangeFunc),
		ttl:          ttl,
		negativeTTL:  o.negativeTTL,
		fetchTimeout: o.fetchTimeout,
	}
	c.lastSweep = c.clock.Now()

	mp := metrics.EnsureMetricsProvider(o.metricsProvider)

	var err error

	if c.hitCounter, err = mp.NewInt64Counter(fmt.Sprintf("%s_hits", cachingSourceName)); err != nil {
		return nil, errors.Wrap(err, "creating hit counter")
	}

	if c.missCounter, err = mp.NewInt64Counter(fmt.Sprintf("%s_misses", cachingSourceName)); err != nil {
		return nil, errors.Wrap(err, "creating miss counter")
	}

	if c.refreshCounter, err = mp.NewInt64Counter(fmt.Sprintf("%s_refreshes", cachingSourceName)); err != nil {
		return nil, errors.Wrap(err, "creating refresh counter")
	}

	if c.refreshFailureCounter, err = mp.NewInt64Counter(fmt.Sprintf("%s_refresh_failures", cachingSourceName)); err != nil {
		return nil, errors.Wrap(err, "creating refresh failure counter")
	}

	if c.rotationCounter, err = mp.NewInt64Counter(fmt.Sprintf("%s_rotations", cachingSourceName)); err != nil {
		return nil, errors.Wrap(err, "creating rotation counter")
	}

	if c.staleReadCounter, err = mp.NewInt64Counter(fmt.Sprintf("%s_stale_reads", cachingSourceName)); err != nil {
		return nil, errors.Wrap(err, "creating stale read counter")
	}

	// A gauge rather than a counter: staleness is a level, and the question it
	// answers — "how old is the value this process is actually using?" — is the
	// one that matters when a backend has been failing quietly.
	if c.stalenessGauge, err = mp.NewFloat64Gauge(fmt.Sprintf("%s_staleness_seconds", cachingSourceName)); err != nil {
		return nil, errors.Wrap(err, "creating staleness gauge")
	}

	// Started last, so the refresh cannot observe a half-built source: the
	// counters it records to exist by the time it can run.
	if o.refreshCtx != nil && o.refreshInterval > 0 {
		refreshCtx, stop := context.WithCancelCause(o.refreshCtx)
		c.stopRefresh = stop
		c.refreshDone = make(chan struct{})

		go c.refreshEvery(refreshCtx, o.refreshInterval)
	}

	return c, nil
}

// GetSecret answers from the cache when it holds an unexpired answer, and
// resolves through the wrapped source otherwise.
func (c *TTLCachingSource) GetSecret(ctx context.Context, name string) (string, error) {
	ctx, op := c.o11y.Begin(ctx)
	defer op.End()

	op.Set(keys.SecretNameKey, name)

	if entry, ok := c.lookup(name); ok && !c.expired(entry) {
		c.hitCounter.Add(ctx, 1)

		if entry.absent {
			return "", op.Error(ErrSecretNotFound, "resolving secret %q", name)
		}

		c.recordStaleness(ctx, entry)

		return entry.value, nil
	}

	c.missCounter.Add(ctx, 1)

	value, err := c.resolve(ctx, name)
	if err == nil {
		return value, nil
	}

	// The held value is the fallback, but only for a failure to reach an
	// answer. ErrSecretNotFound is an answer, and fetch has already dropped the
	// value by the time this runs, so the lookup below finds none for it — the
	// explicit check states the intent rather than relying on that ordering.
	if !stderrors.Is(err, ErrSecretNotFound) {
		if entry, ok := c.lookup(name); ok && !entry.absent {
			c.staleReadCounter.Add(ctx, 1)
			c.recordStaleness(ctx, entry)
			op.Acknowledge(err, "resolving secret %q, serving the value held since %s", name, entry.fetchedAt)

			return entry.value, nil
		}
	}

	return "", op.Error(err, "resolving secret %q", name)
}

// OnChange registers a rotation hook for name.
func (c *TTLCachingSource) OnChange(name string, fn ChangeFunc) func() {
	if fn == nil {
		return func() {}
	}

	c.hooksMu.Lock()
	defer c.hooksMu.Unlock()

	c.nextHookID++
	id := c.nextHookID

	if c.hooks[name] == nil {
		c.hooks[name] = make(map[uint64]ChangeFunc)
	}
	c.hooks[name][id] = fn

	return func() {
		c.hooksMu.Lock()
		defer c.hooksMu.Unlock()

		delete(c.hooks[name], id)
		if len(c.hooks[name]) == 0 {
			delete(c.hooks, name)
		}
	}
}

// Close stops the refresh, waits for it and for every fetch a caller started,
// so the wrapped source is not closed out from under a call in flight, and then
// closes that source. A read that would need the wrapped source once Close has
// begun fails with ErrCachingSourceClosed, unless there is a held value to serve.
//
// The wait is bounded by the fetch timeout for a wrapped source that honors its
// context. One that ignores it can hold Close up for as long as it hangs;
// Shutdown is the form that gives up.
//
// It is idempotent and reports the same error every time: closing the wrapped
// source twice is the wrapped source's problem, and a decorator should not
// create it.
func (c *TTLCachingSource) Close() error {
	return c.Shutdown(context.Background())
}

// Shutdown is Close under the name a do container calls, and it
// stops waiting when ctx is done. The two share one release: whichever is called
// first performs it, and both report how it went.
func (c *TTLCachingSource) Shutdown(ctx context.Context) error {
	return c.closing.Do(ctx, func() error {
		if c.stopRefresh != nil {
			c.stopRefresh(errRefreshStoppedByClose)
			<-c.refreshDone
		}

		c.callsMu.Lock()
		c.closed = true
		c.callsMu.Unlock()

		c.calls.Wait()

		return c.source.Close()
	})
}

// resolve reads name through the wrapped source, collapsing concurrent
// resolutions of one name into a single call.
//
// The fetch runs on a context detached from whichever caller happened to start
// it, since its result belongs to every caller waiting on it and one of them
// giving up must not cancel the others' round-trip. A caller whose own context
// ends first stops waiting and gets that context's error, while the fetch
// continues for the rest. Detaching drops the caller's deadline too, so call
// applies the fetch timeout in its place.
func (c *TTLCachingSource) resolve(ctx context.Context, name string) (string, error) {
	fetchCtx := context.WithoutCancel(ctx)

	return c.join(ctx, name, func() (any, error) {
		// A resolution that started after another one for the same name
		// finished may find the entry already filled, so it re-reads before
		// going to the backend. Callers that joined a flight already in
		// progress never reach this func at all — they share its result — so
		// this covers only the serial case, which is where a stampede of slow
		// callers lands once the first one returns.
		if entry, ok := c.lookup(name); ok && !c.expired(entry) {
			if entry.absent {
				return nil, ErrSecretNotFound
			}

			return entry.value, nil
		}

		return c.fetch(fetchCtx, name)
	})
}

// join runs fn under the flight for name and waits for whichever flight it
// joined, giving up early if ctx ends.
func (c *TTLCachingSource) join(ctx context.Context, name string, fn func() (any, error)) (string, error) {
	ch := c.flight.DoChan(name, fn)

	select {
	case <-ctx.Done():
		return "", errors.Wrapf(ctx.Err(), "resolving %q", name)
	case res := <-ch:
		if res.Err != nil {
			// Passed through unwrapped so a caller's errors.Is(err,
			// ErrSecretNotFound) reads the same whether the miss came from this
			// source or from the provider underneath it.
			return "", res.Err
		}

		value, ok := res.Val.(string)
		if !ok {
			return "", errors.Newf("resolving %q returned %T, want string", name, res.Val)
		}

		return value, nil
	}
}

// call reads name from the wrapped source, giving up after the fetch timeout.
//
// The read has its own goroutine because a SecretSource is free to ignore its
// context, and one that hangs while doing so would otherwise hold the flight,
// and with it every later read of name, for as long as it hung. An abandoned
// read's answer is discarded, and Close still waits for it to return.
func (c *TTLCachingSource) call(ctx context.Context, name string) (string, error) {
	ctx, cancel := context.WithTimeout(ctx, c.fetchTimeout)
	defer cancel()

	type answer struct {
		err   error
		value string
	}

	// Buffered so an abandoned read can deliver its answer and exit.
	answers := make(chan answer, 1)

	c.callsMu.Lock()
	if c.closed {
		c.callsMu.Unlock()

		return "", ErrCachingSourceClosed
	}

	c.calls.Go(func() {
		value, err := c.source.GetSecret(ctx, name)
		answers <- answer{value: value, err: err}
	})
	c.callsMu.Unlock()

	select {
	case a := <-answers:
		return a.value, a.err
	case <-ctx.Done():
		return "", errors.Wrapf(ctx.Err(), "waiting for the wrapped source to answer for %q", name)
	}
}

// fetch reads name from the wrapped source and stores what it gets. It is the
// only place an answer is stored, and therefore the only place a change can be
// observed.
func (c *TTLCachingSource) fetch(ctx context.Context, name string) (string, error) {
	value, err := c.call(ctx, name)
	if err != nil {
		if stderrors.Is(err, ErrSecretNotFound) {
			c.storeAbsent(name)
		}

		return "", err
	}

	oldValue, existed := c.store(name, value)
	if existed && oldValue != value {
		c.rotationCounter.Add(ctx, 1)
		c.notify(name, oldValue, value)
	}

	return value, nil
}

// refreshEvery re-resolves the held secrets until ctx is done.
//
// It sleeps rather than ticks because each wait is jittered independently, and
// it sleeps through the injected clock, so inside a testing/synctest bubble the
// refresh advances with the bubble's fake time and needs no test double.
//
// It logs on the way out, with the reason: once it has stopped, nothing notices
// a rotation until a caller's read does, and a context that ended sooner than
// its owner expected is otherwise invisible.
func (c *TTLCachingSource) refreshEvery(ctx context.Context, interval time.Duration) {
	defer close(c.refreshDone)

	for {
		if err := c.clock.Sleep(ctx, c.jitter(interval)); err != nil {
			c.o11y.Logger().WithValue("reason", context.Cause(ctx).Error()).Info("stopped refreshing cached secrets")

			return
		}

		c.refresh(ctx)
	}
}

// refresh drops the entries nobody reads any more and re-resolves every other
// held secret once. A name remembered as absent is not re-resolved: it expires
// on its own, and the next read of it asks.
//
// The names are snapshotted first so the map is not held across the round
// trips, and each one goes through the flight, so a refresh and a caller's cold
// read of the same name cost one backend call between them rather than two.
func (c *TTLCachingSource) refresh(ctx context.Context) {
	ctx, op := c.o11y.BeginCustom(ctx, "refresh")
	defer op.End()

	for _, name := range c.names() {
		// Checked between names rather than only at the sleep, so a Close
		// midway through a wide refresh stops at the next name instead of
		// working through the rest of them.
		if ctx.Err() != nil {
			return
		}

		c.refreshCounter.Add(ctx, 1)

		if _, err := c.join(ctx, name, func() (any, error) { return c.fetch(ctx, name) }); err != nil {
			c.refreshFailureCounter.Add(ctx, 1)

			// The entry is deliberately left as it was — value and fetchedAt
			// both — so reads keep being answered from it and its staleness
			// keeps growing where the gauge can be seen. Stamping it fresh
			// would hide exactly the failure worth alerting on.
			op.Acknowledge(err, "refreshing secret %q", name)
		}
	}
}

// notify runs name's hooks, each on its own goroutine.
//
// Off the calling goroutine because the caller is either a refresh, which must
// keep sweeping, or a read, which is somebody's request. Contained because a
// hook is caller-supplied code — re-deriving a keyring, rebuilding a client —
// and a panic in it should cost the rotation, not the process.
func (c *TTLCachingSource) notify(name, oldValue, newValue string) {
	c.hooksMu.RLock()
	hooks := slices.Collect(maps.Values(c.hooks[name]))
	c.hooksMu.RUnlock()

	logger := c.o11y.Logger().WithValue(keys.SecretNameKey, name)

	for _, hook := range hooks {
		go func() {
			if err := panicking.Contain(func() error { hook(oldValue, newValue); return nil }); err != nil {
				logger.Error("running a rotation hook", err)
			}
		}()
	}
}

// lookup returns the held entry for name, if there is one, and marks it read.
// An entry that has gone unread for too long is dropped rather than returned, so
// what a caller gets does not depend on whether a sweep happened to run first.
func (c *TTLCachingSource) lookup(name string) (cachedSecret, bool) {
	c.entriesMu.Lock()
	defer c.entriesMu.Unlock()

	entry, ok := c.entries[name]
	if !ok {
		return cachedSecret{}, false
	}

	if c.forgettable(name, entry) {
		delete(c.entries, name)

		return cachedSecret{}, false
	}

	entry.lastRead = c.clock.Now()
	c.entries[name] = entry

	return entry, true
}

// store records a freshly fetched value, reporting what it replaced. The
// comparison a caller makes against the returned value happens under the same
// lock that installed the new one, so two fetches racing on a name cannot both
// report the same change.
func (c *TTLCachingSource) store(name, value string) (oldValue string, existed bool) {
	c.entriesMu.Lock()
	defer c.entriesMu.Unlock()

	now := c.clock.Now()
	entry := cachedSecret{value: value, fetchedAt: now, lastRead: now}

	previous, held := c.entries[name]
	if held {
		// Carried over, because a refresh stores too and is not a read.
		entry.lastRead = previous.lastRead
	}

	c.entries[name] = entry
	c.sweepIfDue()

	return previous.value, held && !previous.absent
}

// storeAbsent replaces whatever is held for name with the fact that it does not
// exist, or with nothing when absence is not cached.
func (c *TTLCachingSource) storeAbsent(name string) {
	c.entriesMu.Lock()
	defer c.entriesMu.Unlock()

	if c.negativeTTL == 0 {
		delete(c.entries, name)

		return
	}

	now := c.clock.Now()
	c.entries[name] = cachedSecret{absent: true, fetchedAt: now, lastRead: now}
	c.sweepIfDue()
}

// names drops the forgettable entries and snapshots the names that hold a value.
func (c *TTLCachingSource) names() []string {
	c.entriesMu.Lock()
	defer c.entriesMu.Unlock()

	c.sweep()

	names := make([]string, 0, len(c.entries))
	for name := range c.entries {
		if !c.entries[name].absent {
			names = append(names, name)
		}
	}

	return names
}

// sweepIfDue sweeps when the last one is older than the shorter of the TTL
// and the negative TTL. It is what forgets names in a source with no refresh,
// and the interval is what keeps a run of cold reads from walking the whole map
// once each. The caller holds entriesMu.
func (c *TTLCachingSource) sweepIfDue() {
	interval := c.ttl
	if c.negativeTTL > 0 {
		interval = min(interval, c.negativeTTL)
	}

	if c.clock.Since(c.lastSweep) >= interval {
		c.sweep()
	}
}

// sweep drops every forgettable entry. The caller holds entriesMu.
func (c *TTLCachingSource) sweep() {
	c.lastSweep = c.clock.Now()

	maps.DeleteFunc(c.entries, c.forgettable)
}

// forgettable reports whether there is no longer a reason to hold entry: an
// absence that has expired, or a value nobody has read for idleTTLs TTLs and
// nobody has a hook on.
func (c *TTLCachingSource) forgettable(name string, entry cachedSecret) bool {
	if entry.absent {
		return c.expired(entry)
	}

	// Divided rather than multiplying the TTL, which a very long one overflows.
	if c.clock.Since(entry.lastRead)/idleTTLs < c.ttl {
		return false
	}

	c.hooksMu.RLock()
	defer c.hooksMu.RUnlock()

	return len(c.hooks[name]) == 0
}

// expired reports whether entry has outlived the TTL that applies to it.
func (c *TTLCachingSource) expired(entry cachedSecret) bool {
	ttl := c.ttl
	if entry.absent {
		ttl = c.negativeTTL
	}

	return c.clock.Since(entry.fetchedAt) >= ttl
}

// recordStaleness reports how old the value being served is.
func (c *TTLCachingSource) recordStaleness(ctx context.Context, entry cachedSecret) {
	c.stalenessGauge.Record(ctx, c.clock.Since(entry.fetchedAt).Seconds())
}
