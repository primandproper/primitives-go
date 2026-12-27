package memory

import (
	"cmp"
	"context"
	"slices"
	"sync"
	"sync/atomic"
	"testing"
	"time"

	"github.com/primandproper/primitives-go/v3/clock"
	"github.com/primandproper/primitives-go/v3/distributedlock"
	"github.com/primandproper/primitives-go/v3/errors"

	"github.com/shoenig/test/must"
	"pgregory.net/rapid"
)

// steppedClock is a clock that moves only when the test moves it, so expiry is
// a function of the operation sequence rather than of how fast it ran. It is
// atomic because the concurrent property advances it from several goroutines.
type steppedClock struct {
	elapsed atomic.Int64
}

var _ clock.Clock = (*steppedClock)(nil)

func (c *steppedClock) Now() time.Time {
	return time.Date(2000, time.January, 1, 0, 0, 0, 0, time.UTC).Add(time.Duration(c.elapsed.Load()))
}

func (c *steppedClock) Since(t time.Time) time.Duration { return c.Now().Sub(t) }
func (c *steppedClock) advance(d time.Duration)         { c.elapsed.Add(int64(d)) }

func (c *steppedClock) Sleep(context.Context, time.Duration) error {
	panic("steppedClock does not sleep: advance it instead")
}

func (c *steppedClock) NewTicker(time.Duration) clock.Ticker {
	panic("steppedClock has no tickers: the Locker has no background goroutine")
}

// Durations are whole seconds so that an advance often lands on a deadline
// exactly, and keys come from a small alphabet so that operations collide.
//
// The generators are functions rather than package variables because the two
// properties run in parallel, and a rapid.Generator is not safe to share.
var lockKeys = []string{"a", "b", "c"}

func lockKeyGen() *rapid.Generator[string]        { return rapid.SampledFrom(lockKeys) }
func ttlGen() *rapid.Generator[time.Duration]     { return rapid.Map(rapid.IntRange(1, 4), seconds) }
func advanceGen() *rapid.Generator[time.Duration] { return rapid.Map(rapid.IntRange(0, 3), seconds) }

func seconds(n int) time.Duration { return time.Duration(n) * time.Second }

// issuedLock is a handle the Locker returned, with what the handle should
// report. Handles are kept after they are released, lapse or are superseded,
// because what a dead handle can do is half of what is being tested.
type issuedLock struct {
	handle distributedlock.Lock
	key    string
	fence  uint64
	ttl    time.Duration
}

// holder is the model's record of who has a key, and until when.
type holder struct {
	lock     *issuedLock
	deadline time.Time
}

// lockMachine drives the Locker and a map of key to holder with the same
// operations, and fails as soon as they disagree.
type lockMachine struct {
	sut     *Locker
	clock   *steppedClock
	holders map[string]holder
	// lastFence is the newest fencing token seen for each key.
	lastFence map[string]uint64
	issued    []*issuedLock
}

// live returns the holder of key, if its deadline has not arrived. The deadline
// itself is already expired.
func (m *lockMachine) live(key string) (holder, bool) {
	h, ok := m.holders[key]

	return h, ok && m.clock.Now().Before(h.deadline)
}

func (m *lockMachine) holds(l *issuedLock) bool {
	h, ok := m.live(l.key)

	return ok && h.lock == l
}

func (m *lockMachine) drawIssued(t *rapid.T) *issuedLock {
	if len(m.issued) == 0 {
		t.Skip("no lock has been issued yet")
	}

	return m.issued[rapid.IntRange(0, len(m.issued)-1).Draw(t, "issued")]
}

func (m *lockMachine) Acquire(t *rapid.T) {
	key := lockKeyGen().Draw(t, "key")
	ttl := ttlGen().Draw(t, "ttl")

	got, err := m.sut.Acquire(t.Context(), key, ttl)

	if _, held := m.live(key); held {
		must.ErrorIs(t, err, distributedlock.ErrLockNotAcquired)
		must.Nil(t, got)

		return
	}

	must.NoError(t, err)

	// Greater, and not greater by one: gaps are documented as normal.
	must.Greater(t, m.lastFence[key], got.Token())

	l := &issuedLock{handle: got, key: key, fence: got.Token(), ttl: ttl}
	m.lastFence[key] = l.fence
	m.holders[key] = holder{lock: l, deadline: m.clock.Now().Add(ttl)}
	m.issued = append(m.issued, l)
}

func (m *lockMachine) AcquireInvalid(t *rapid.T) {
	_, err := m.sut.Acquire(t.Context(), "", ttlGen().Draw(t, "ttl"))
	must.ErrorIs(t, err, distributedlock.ErrEmptyKey)

	_, err = m.sut.Acquire(t.Context(), lockKeyGen().Draw(t, "key"), seconds(rapid.IntRange(-2, 0).Draw(t, "invalidTTL")))
	must.ErrorIs(t, err, distributedlock.ErrInvalidTTL)
}

func (m *lockMachine) Release(t *rapid.T) {
	l := m.drawIssued(t)

	err := l.handle.Release(t.Context())

	if !m.holds(l) {
		must.ErrorIs(t, err, distributedlock.ErrLockNotHeld)

		return
	}

	must.NoError(t, err)
	delete(m.holders, l.key)
}

func (m *lockMachine) Refresh(t *rapid.T) {
	l := m.drawIssued(t)
	ttl := ttlGen().Draw(t, "ttl")

	err := l.handle.Refresh(t.Context(), ttl)

	if !m.holds(l) {
		must.ErrorIs(t, err, distributedlock.ErrLockNotHeld)

		return
	}

	must.NoError(t, err)

	l.ttl = ttl
	m.holders[l.key] = holder{lock: l, deadline: m.clock.Now().Add(ttl)}
}

func (m *lockMachine) RefreshInvalid(t *rapid.T) {
	l := m.drawIssued(t)

	err := l.handle.Refresh(t.Context(), seconds(rapid.IntRange(-2, 0).Draw(t, "invalidTTL")))
	must.ErrorIs(t, err, distributedlock.ErrInvalidTTL)
}

func (m *lockMachine) AdvanceClock(t *rapid.T) {
	m.clock.advance(advanceGen().Draw(t, "advance"))
}

// Check compares every key's holder with the model's after every operation, so
// an operation on one key that disturbed another is seen at once. It reads the
// Locker's map because Acquire, the only public way to ask whether a key is
// held, would take it.
//
// Expired entries are ignored on both sides: when they are swept is not
// promised.
func (m *lockMachine) Check(t *rapid.T) {
	type owner struct {
		Deadline time.Time
		Token    string
	}

	want, got := map[string]owner{}, map[string]owner{}

	for _, key := range lockKeys {
		if h, ok := m.live(key); ok {
			handle, isLock := h.lock.handle.(*lock)
			must.True(t, isLock)

			want[key] = owner{Token: handle.token, Deadline: h.deadline}
		}
	}

	for key, h := range m.sut.held {
		if m.clock.Now().Before(h.expires) {
			got[key] = owner{Token: h.token, Deadline: h.expires}
		}
	}

	must.Eq(t, want, got)

	for _, l := range m.issued {
		must.EqOp(t, l.key, l.handle.Key())
		must.EqOp(t, l.fence, l.handle.Token())
		must.EqOp(t, l.ttl, l.handle.TTL())
	}
}

// TestProperty_Locker_MatchesModel runs random sequences of acquires, releases,
// refreshes and clock advances over a few keys against a map of key to holder.
// Every handle ever issued stays in play, so expired, released and superseded
// ones keep trying to release and refresh.
func TestProperty_Locker_MatchesModel(T *testing.T) {
	T.Parallel()

	rapid.Check(T, func(t *rapid.T) {
		clk := &steppedClock{}

		sut, err := NewLocker(WithClock(clk))
		must.NoError(t, err)

		t.Repeat(rapid.StateMachineActions(&lockMachine{
			sut:       sut,
			clock:     clk,
			holders:   map[string]holder{},
			lastFence: map[string]uint64{},
		}))
	})
}

type lockOp int

const (
	opAcquire lockOp = iota
	opRelease
	opRefresh
	opAdvance
)

// lockStep is one operation of a worker's script, drawn before any worker
// starts because a rapid.T may not be drawn from concurrently.
type lockStep struct {
	Key    string
	Op     lockOp
	Handle int
	TTL    time.Duration
	By     time.Duration
}

func lockStepGen() *rapid.Generator[lockStep] {
	return rapid.Custom(func(t *rapid.T) lockStep {
		return lockStep{
			Op:     rapid.SampledFrom([]lockOp{opAcquire, opAcquire, opRelease, opRefresh, opAdvance}).Draw(t, "op"),
			Key:    lockKeyGen().Draw(t, "key"),
			Handle: rapid.IntRange(0, 9).Draw(t, "handle"),
			TTL:    ttlGen().Draw(t, "ttl"),
			By:     advanceGen().Draw(t, "by"),
		}
	})
}

// acquisition is what one worker saw of one lock it acquired. Clock readings
// are taken either side of a call, so they bound the one the Locker used.
type acquisition struct {
	acquiredBy time.Time // read after Acquire returned
	// notBefore and notAfter bound the current deadline.
	notBefore time.Time
	notAfter  time.Time
	handle    distributedlock.Lock
	released  bool
}

// lockWorker runs one script and records what happened. It asserts nothing
// itself: a failed must has to run on the goroutine rapid called.
type lockWorker struct {
	sut      *Locker
	clock    *steppedClock
	newest   map[string]*atomic.Uint64
	acquired []*acquisition
	problems []string
}

func (w *lockWorker) problem(msg string) { w.problems = append(w.problems, msg) }

func (w *lockWorker) acquire(ctx context.Context, step *lockStep) {
	newestBefore := w.newest[step.Key].Load()
	before := w.clock.Now()
	handle, err := w.sut.Acquire(ctx, step.Key, step.TTL)
	after := w.clock.Now()

	if err != nil {
		if !errors.Is(err, distributedlock.ErrLockNotAcquired) {
			w.problem("unexpected Acquire error: " + err.Error())
		}

		return
	}

	if handle.Token() <= newestBefore {
		w.problem("fencing token did not rise above one already handed out for the key")
	}

	// Publish the token, keeping the highest: another worker may already have
	// published a newer one.
	for {
		seen := w.newest[step.Key].Load()
		if seen >= handle.Token() || w.newest[step.Key].CompareAndSwap(seen, handle.Token()) {
			break
		}
	}

	w.acquired = append(w.acquired, &acquisition{
		handle:     handle,
		acquiredBy: after,
		notBefore:  before.Add(step.TTL),
		notAfter:   after.Add(step.TTL),
	})
}

// use releases or refreshes one of the worker's own handles, live or dead.
func (w *lockWorker) use(ctx context.Context, step *lockStep) {
	if len(w.acquired) == 0 {
		return
	}

	a := w.acquired[step.Handle%len(w.acquired)]

	// Read before the call: whatever is already true here is still true during it.
	superseded := w.newest[a.handle.Key()].Load() > a.handle.Token()
	before := w.clock.Now()

	var err error
	if step.Op == opRelease {
		err = a.handle.Release(ctx)
	} else {
		err = a.handle.Refresh(ctx, step.TTL)
	}

	after := w.clock.Now()

	if err != nil {
		if !errors.Is(err, distributedlock.ErrLockNotHeld) {
			w.problem("unexpected error from a handle: " + err.Error())
		}

		// Nobody else can end a lock that is unexpired and unreleased.
		if !a.released && after.Before(a.notBefore) {
			w.problem("a live lock was reported as not held")
		}

		return
	}

	switch {
	case a.released:
		w.problem("a released lock was released or refreshed again")
	case superseded:
		w.problem("a superseded lock was released or refreshed")
	case !before.Before(a.notAfter):
		w.problem("an expired lock was released or refreshed")
	}

	if step.Op == opRelease {
		a.released = true

		return
	}

	a.notBefore, a.notAfter = before.Add(step.TTL), after.Add(step.TTL)
}

func (w *lockWorker) run(ctx context.Context, script []lockStep) {
	for i := range script {
		step := &script[i]

		switch step.Op {
		case opAcquire:
			w.acquire(ctx, step)
		case opRelease, opRefresh:
			w.use(ctx, step)
		case opAdvance:
			w.clock.advance(step.By)
		}
	}
}

// TestProperty_Locker_ConcurrentHoldersExclude runs several scripts of
// operations at once, sharing keys and a clock, and checks what every
// interleaving owes: a key changes hands only once its last holder released it
// or ran out of time, its tokens rise, and a dead handle does nothing.
func TestProperty_Locker_ConcurrentHoldersExclude(T *testing.T) {
	T.Parallel()

	rapid.Check(T, func(t *rapid.T) {
		scripts := rapid.SliceOfN(rapid.SliceOfN(lockStepGen(), 1, 30), 2, 6).Draw(t, "scripts")
		clk := &steppedClock{}

		sut, err := NewLocker(WithClock(clk))
		must.NoError(t, err)

		newest := map[string]*atomic.Uint64{}
		for _, key := range lockKeys {
			newest[key] = &atomic.Uint64{}
		}

		workers := make([]*lockWorker, len(scripts))
		start := make(chan struct{})

		var wg sync.WaitGroup

		for i, script := range scripts {
			w := &lockWorker{sut: sut, clock: clk, newest: newest}
			workers[i] = w

			wg.Go(func() {
				<-start
				w.run(t.Context(), script)
			})
		}

		close(start)
		wg.Wait()

		byKey := map[string][]*acquisition{}

		for _, w := range workers {
			for _, problem := range w.problems {
				t.Errorf("%s", problem)
			}

			for _, a := range w.acquired {
				byKey[a.handle.Key()] = append(byKey[a.handle.Key()], a)
			}
		}

		for key, history := range byKey {
			slices.SortFunc(history, func(a, b *acquisition) int { return cmp.Compare(a.handle.Token(), b.handle.Token()) })

			for i, next := range history[1:] {
				prev := history[i]

				must.Less(t, next.handle.Token(), prev.handle.Token(), must.Sprintf("tokens of key %q", key))
				must.True(t, prev.released || !next.acquiredBy.Before(prev.notBefore),
					must.Sprintf("key %q was acquired while token %d still held it", key, prev.handle.Token()))
			}
		}
	})
}
