package memory

import (
	"context"
	"maps"
	"slices"
	"strings"
	"testing"
	"time"

	"github.com/primandproper/primitives-go/v3/cache"
	"github.com/primandproper/primitives-go/v3/clock"

	"github.com/shoenig/test"
	"github.com/shoenig/test/must"
	"pgregory.net/rapid"
)

// steppedClock is a clock that moves only when the test moves it, so expiry is
// a function of the operation sequence rather than of how fast it ran.
type steppedClock struct {
	now time.Time
}

var _ clock.Clock = (*steppedClock)(nil)

func (c *steppedClock) Now() time.Time                  { return c.now }
func (c *steppedClock) Since(t time.Time) time.Duration { return c.now.Sub(t) }

func (c *steppedClock) Sleep(context.Context, time.Duration) error {
	panic("steppedClock does not sleep: advance it instead")
}

func (c *steppedClock) NewTicker(time.Duration) clock.Ticker {
	panic("steppedClock has no tickers: these properties run without a janitor")
}

// modelEntry is the model's record of one stored value. A zero ExpiresAt never
// expires, as in the cache.
//
// Its fields are exported only so that a failing comparison prints a diff.
type modelEntry struct {
	ExpiresAt time.Time
	Value     *int
}

// cacheModel is the specification the cache is checked against: a map with
// deadlines, written to be obviously correct rather than fast.
//
// It holds what is physically stored, not only what is live, because a bounded
// cache's behavior depends on the difference. Expiry is lazy — an expired
// entry stays until a read discovers it — and until then it occupies a slot,
// so a write that overflows the bound can push out a live entry while an
// expired one stays. A model of only live entries would call that a bug.
type cacheModel struct {
	now           func() time.Time
	entries       map[string]modelEntry
	order         [][]string
	maxEntries    int
	defaultExpiry time.Duration
	policy        EvictionPolicy
}

func (m *cacheModel) bounded() bool { return m.maxEntries > 0 }

// live reports the entry for key if it is stored and its deadline has not
// arrived. The deadline itself is already expired.
func (m *cacheModel) live(key string) (modelEntry, bool) {
	e, ok := m.entries[key]
	if !ok || (!e.ExpiresAt.IsZero() && !m.now().Before(e.ExpiresAt)) {
		return modelEntry{}, false
	}

	return e, true
}

// newEntry stamps value with the deadline a write's expiry resolves to:
// zero takes the cache default, and a non-positive result never expires.
func (m *cacheModel) newEntry(value *int, expiry time.Duration) modelEntry {
	if expiry == 0 {
		expiry = m.defaultExpiry
	}

	e := modelEntry{Value: value}
	if expiry > 0 {
		e.ExpiresAt = m.now().Add(expiry)
	}

	return e
}

// promote moves keys to the front of the eviction order as one group. The keys
// of one group were written by one call, and the cache does not promise which
// of them it considers newer, so the model does not either.
func (m *cacheModel) promote(keys ...string) {
	if !m.bounded() || len(keys) == 0 {
		return
	}

	for _, key := range keys {
		m.forgetOrder(key)
	}

	m.order = slices.Insert(m.order, 0, slices.Clone(keys))
}

func (m *cacheModel) forgetOrder(key string) {
	for i, group := range m.order {
		if j := slices.Index(group, key); j >= 0 {
			m.order[i] = slices.Delete(group, j, j+1)
			if len(m.order[i]) == 0 {
				m.order = slices.Delete(m.order, i, i+1)
			}

			return
		}
	}
}

func (m *cacheModel) remove(key string) {
	delete(m.entries, key)
	m.forgetOrder(key)
}

// overflow drops entries from the back of the order until the bound holds.
//
// When the bound cuts through a group, the model cannot say which of its
// members go, because the cache does not promise that. It asks stored instead
// — whether the cache still holds a key — and checks only what it can: that
// exactly the right number of that group's members went.
func (m *cacheModel) overflow(t *rapid.T, stored func(string) bool) {
	if !m.bounded() {
		return
	}

	for len(m.entries) > m.maxEntries {
		need := len(m.entries) - m.maxEntries
		group := slices.Clone(m.order[len(m.order)-1])

		if len(group) <= need {
			for _, key := range group {
				m.remove(key)
			}

			continue
		}

		var gone []string

		for _, key := range group {
			if !stored(key) {
				gone = append(gone, key)
			}
		}

		must.SliceLen(t, need, gone, must.Sprintf("evicting %d of the tied group %q", need, group))

		for _, key := range gone {
			m.remove(key)
		}
	}
}

// cacheMachine drives the cache and the model with the same operations and
// fails as soon as they disagree.
type cacheMachine struct {
	sut   *Cache[int]
	clock *steppedClock
	model *cacheModel
}

// Keys are drawn from a small alphabet so that operations collide — the same
// key written, read and deleted within one sequence — and so that prefixes
// overlap, which is the only way DeleteByPrefix is tested against anything.
var (
	keyGen    = rapid.StringMatching(`[ab]{0,3}`)
	prefixGen = rapid.StringMatching(`[ab]{0,2}`)
	valueGen  = rapid.Ptr(rapid.IntRange(0, 9), true)
	// expiryGen is a write's WithExpiry: 0 takes the default, a negative value
	// never expires, and a positive one is whole seconds so that a clock
	// advance lands on a deadline exactly often enough to test the boundary.
	expiryGen  = rapid.Map(rapid.IntRange(-1, 3), func(n int) time.Duration { return time.Duration(n) * time.Second })
	advanceGen = rapid.Map(rapid.IntRange(0, 3), func(n int) time.Duration { return time.Duration(n) * time.Second })
)

func (c *cacheMachine) stored(key string) bool {
	_, ok := c.sut.cache[key]
	return ok
}

func (c *cacheMachine) Get(t *rapid.T) {
	key := keyGen.Draw(t, "key")

	got, err := c.sut.Get(t.Context(), key)

	if e, ok := c.model.live(key); ok {
		must.NoError(t, err)
		test.Eq(t, e.Value, got)

		if c.model.policy == EvictLeastRecentlyUsed {
			c.model.promote(key)
		}

		return
	}

	test.ErrorIs(t, err, cache.ErrNotFound)
	test.Nil(t, got)

	// A read that finds an expired entry is what evicts it.
	c.model.remove(key)
}

func (c *cacheMachine) GetMany(t *rapid.T) {
	keys := rapid.SliceOfN(keyGen, 0, 4).Draw(t, "keys")

	got, err := c.sut.GetMany(t.Context(), keys)
	must.NoError(t, err)

	want := map[string]*int{}

	var expired []string

	for _, key := range keys {
		if e, ok := c.model.live(key); ok {
			want[key] = e.Value

			if c.model.policy == EvictLeastRecentlyUsed {
				c.model.promote(key)
			}
		} else if _, stored := c.model.entries[key]; stored {
			expired = append(expired, key)
		}
	}

	for _, key := range expired {
		c.model.remove(key)
	}

	test.Eq(t, want, got)
}

func (c *cacheMachine) Set(t *rapid.T) {
	key := keyGen.Draw(t, "key")
	value := valueGen.Draw(t, "value")
	expiry := expiryGen.Draw(t, "expiry")

	must.NoError(t, c.sut.Set(t.Context(), key, value, cache.WithExpiry(expiry)))

	c.model.entries[key] = c.model.newEntry(value, expiry)
	c.model.promote(key)
	c.model.overflow(t, c.stored)
}

func (c *cacheMachine) SetIfPresent(t *rapid.T) {
	key := keyGen.Draw(t, "key")
	value := valueGen.Draw(t, "value")
	expiry := expiryGen.Draw(t, "expiry")

	err := c.sut.SetIfPresent(t.Context(), key, value, cache.WithExpiry(expiry))

	if _, ok := c.model.live(key); !ok {
		// Refused, and an expired entry is left where it was: this is a
		// write path, and only reads evict for expiry.
		test.ErrorIs(t, err, cache.ErrNotFound)

		return
	}

	must.NoError(t, err)

	c.model.entries[key] = c.model.newEntry(value, expiry)
	c.model.promote(key)
}

func (c *cacheMachine) SetMany(t *rapid.T) {
	items := rapid.MapOfN(keyGen, valueGen, 0, 4).Draw(t, "items")
	expiry := expiryGen.Draw(t, "expiry")

	must.NoError(t, c.sut.SetMany(t.Context(), items, cache.WithExpiry(expiry)))

	for key, value := range items {
		c.model.entries[key] = c.model.newEntry(value, expiry)
	}

	c.model.promote(slices.Sorted(maps.Keys(items))...)
	c.model.overflow(t, c.stored)
}

func (c *cacheMachine) Delete(t *rapid.T) {
	key := keyGen.Draw(t, "key")

	must.NoError(t, c.sut.Delete(t.Context(), key))

	c.model.remove(key)
}

func (c *cacheMachine) DeleteMany(t *rapid.T) {
	keys := rapid.SliceOfN(keyGen, 0, 4).Draw(t, "keys")

	must.NoError(t, c.sut.DeleteMany(t.Context(), keys))

	for _, key := range keys {
		c.model.remove(key)
	}
}

func (c *cacheMachine) DeleteByPrefix(t *rapid.T) {
	prefix := prefixGen.Draw(t, "prefix")

	must.NoError(t, c.sut.DeleteByPrefix(t.Context(), prefix))

	for key := range c.model.entries {
		if strings.HasPrefix(key, prefix) {
			c.model.remove(key)
		}
	}
}

func (c *cacheMachine) Flush(t *rapid.T) {
	must.NoError(t, c.sut.Flush(t.Context()))

	clear(c.model.entries)
	c.model.order = nil
}

func (c *cacheMachine) AdvanceClock(t *rapid.T) {
	c.clock.now = c.clock.now.Add(advanceGen.Draw(t, "advance"))
}

// Check compares what the cache stores with what the model says it stores,
// after every operation. It reads the map directly rather than through Get,
// because a Get is itself an operation — it promotes under LRU and evicts what
// it finds expired — and an invariant check that changed the state it checked
// would be testing a different sequence from the one rapid reports.
func (c *cacheMachine) Check(t *rapid.T) {
	stored := make(map[string]modelEntry, len(c.sut.cache))
	for key, e := range c.sut.cache {
		stored[key] = modelEntry{Value: e.value, ExpiresAt: e.expiresAt}
	}

	test.Eq(t, c.model.entries, stored)

	if !c.model.bounded() {
		return
	}

	test.LessEq(t, c.model.maxEntries, len(c.sut.cache))

	// The eviction index has to name exactly the stored keys. A key it still
	// holds after the entry left counts against the bound and is evicted in
	// place of a live entry later — a disagreement the model would only see
	// several operations on, if the sequence happened to fill the cache in
	// the right order. Checked here it is seen on the operation that caused it.
	test.Eq(t, slices.Sorted(maps.Keys(c.sut.cache)), slices.Sorted(maps.Keys(c.sut.index.elements)))
	test.EqOp(t, len(c.sut.index.elements), c.sut.index.order.Len())
}

// TestProperty_MemoryCache_MatchesModel runs random sequences of every
// operation the cache has — reads, writes, conditional writes, batches,
// deletes by key, by batch and by prefix, flushes and clock advances — against
// a map with deadlines, unbounded and bounded under both eviction policies,
// and fails on the first operation where the two disagree.
func TestProperty_MemoryCache_MatchesModel(T *testing.T) {
	T.Parallel()

	rapid.Check(T, func(t *rapid.T) {
		defaultExpiry := rapid.SampledFrom([]time.Duration{0, time.Second, 2 * time.Second}).Draw(t, "defaultExpiry")
		maxEntries := rapid.IntRange(0, 4).Draw(t, "maxEntries")
		policy := rapid.SampledFrom([]EvictionPolicy{EvictLeastRecentlyUsed, EvictOldestWritten}).Draw(t, "policy")

		sut, err := NewInMemoryCache[int](defaultExpiry, WithMaxEntries(maxEntries, policy))
		must.NoError(t, err)

		// Swapped in after construction, which is only safe because no
		// janitor was asked for: there is no goroutine reading the clock.
		clk := &steppedClock{now: time.Date(2000, time.January, 1, 0, 0, 0, 0, time.UTC)}
		sut.clock = clk

		t.Repeat(rapid.StateMachineActions(&cacheMachine{
			sut:   sut,
			clock: clk,
			model: &cacheModel{
				now:           func() time.Time { return clk.now },
				entries:       map[string]modelEntry{},
				maxEntries:    maxEntries,
				defaultExpiry: defaultExpiry,
				policy:        policy,
			},
		}))
	})
}
