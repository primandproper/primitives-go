package idempotency

import (
	"context"
	"testing"

	"github.com/primandproper/primitives-go/v3/cache"
	cachememory "github.com/primandproper/primitives-go/v3/cache/memory"
	"github.com/primandproper/primitives-go/v3/distributedlock"
	dlmemory "github.com/primandproper/primitives-go/v3/distributedlock/memory"
	platformerrors "github.com/primandproper/primitives-go/v3/errors"

	"github.com/shoenig/test"
	"github.com/shoenig/test/must"
	"pgregory.net/rapid"
)

// errPropertyWork is what a failing call's work returns.
var errPropertyWork = platformerrors.New("the work failed")

// managerModel is what the Manager is checked against: a map from key to the
// one completed result it holds. A key with no entry has nothing recorded and,
// crucially, nothing in flight — every call in the sequence has returned, so a
// claim that outlives its call is a bug, not a state.
//
// Its fields are exported only so that a failing comparison prints a diff.
type managerModel struct {
	Completed map[Key]modelRecord
}

type modelRecord struct {
	Fingerprint Fingerprint
	Name        string
}

// managerMachine drives a Manager and the model with the same calls.
//
// The store and locker honor their context the way the network-backed ones
// do, and a call may cancel its own context partway through its work. That is
// the client disconnect the commit and release have to survive: without the
// detached context, a cancelled call leaves its claim behind and the model's
// "nothing in flight" fails.
//
// The lock may also fail to release, after the claim, after the commit or
// release, or both, under either store failure policy. The model does not
// change for it: a release failure arrives once the outcome is settled, so it
// must not alter what the call returns, whether the work ran, or what the
// store is left holding.
type managerMachine struct {
	sut     *Manager[payload]
	failing *releaseFailingLocker
	model   managerModel
}

var (
	propertyKeyGen         = rapid.SampledFrom([]Key{"k1", "k2", "k3"})
	propertyFingerprintGen = rapid.SampledFrom([]Fingerprint{"fp-a", "fp-b"})
	propertyNameGen        = rapid.StringMatching(`[a-z]{1,4}`)
	// propertyReleaseFailureGen picks which of a call's lock acquisitions fail
	// to release.
	propertyReleaseFailureGen = rapid.SampledFrom([][]int{
		nil,
		{claimAcquisition},
		{finishAcquisition},
		{claimAcquisition, finishAcquisition},
	})
)

// Do makes one call: its work succeeds or fails, the client may or may not
// disconnect while it runs, and the lock may fail to release.
func (m *managerMachine) Do(t *rapid.T) {
	key := propertyKeyGen.Draw(t, "key")
	fingerprint := propertyFingerprintGen.Draw(t, "fingerprint")
	name := propertyNameGen.Draw(t, "name")
	succeeds := rapid.Bool().Draw(t, "succeeds")
	disconnects := rapid.Bool().Draw(t, "disconnects")
	m.failing.arm(propertyReleaseFailureGen.Draw(t, "releaseFailsOn")...)

	ctx, cancel := context.WithCancel(t.Context())
	defer cancel()

	var ran int

	res, err := m.sut.Do(ctx, key, fingerprint, func(context.Context) (*payload, error) {
		ran++

		if disconnects {
			cancel()
		}

		if !succeeds {
			return nil, errPropertyWork
		}

		return &payload{Name: name}, nil
	})

	recorded, found := m.model.Completed[key]

	switch {
	case found && recorded.Fingerprint != fingerprint:
		test.ErrorIs(t, err, ErrFingerprintMismatch)
		test.EqOp(t, 0, ran)
	case found:
		must.NoError(t, err)
		test.True(t, res.Replayed)
		test.EqOp(t, recorded.Name, res.Value.Name)
		test.EqOp(t, 0, ran)
	case succeeds:
		must.NoError(t, err)
		test.False(t, res.Replayed)
		test.EqOp(t, name, res.Value.Name)
		test.EqOp(t, 1, ran)

		m.model.Completed[key] = modelRecord{Fingerprint: fingerprint, Name: name}
	default:
		test.ErrorIs(t, err, errPropertyWork)
		test.EqOp(t, 1, ran)
	}
}

// Check holds after every call: the store holds exactly the model's completed
// records, and nothing else — no claim stranded by a call that has returned.
func (m *managerMachine) Check(t *rapid.T) {
	for _, key := range []Key{"k1", "k2", "k3"} {
		record, err := m.sut.store.Get(t.Context(), m.sut.storeKey(scopeKey("", key)))

		want, found := m.model.Completed[key]
		if !found {
			test.ErrorIs(t, err, cache.ErrNotFound, test.Sprintf("key %q", key))

			continue
		}

		must.NoError(t, err)
		test.EqOp(t, StateCompleted, record.State)
		test.Eq(t, want, modelRecord{Fingerprint: record.Fingerprint, Name: record.Value.Name})
	}
}

func TestProperty_Manager_MatchesModel(t *testing.T) {
	t.Parallel()

	rapid.Check(t, func(rt *rapid.T) {
		inner, err := cachememory.NewInMemoryCache[Record[payload]](0)
		must.NoError(rt, err)

		locker, err := dlmemory.NewLocker()
		must.NoError(rt, err)

		failing := &releaseFailingLocker{inner: locker, err: distributedlock.ErrLockNotHeld}

		scoped, err := distributedlock.NewScopedLocker(failing)
		must.NoError(rt, err)

		policy := rapid.SampledFrom([]StoreFailurePolicy{FailClosed, FailOpen}).Draw(rt, "policy")

		sut, err := NewManager(&ctxStore{Cache: inner}, &ctxLocker{inner: scoped}, WithStoreFailurePolicy(policy))
		must.NoError(rt, err)

		machine := &managerMachine{sut: sut, failing: failing, model: managerModel{Completed: map[Key]modelRecord{}}}

		rt.Repeat(map[string]func(*rapid.T){
			"Do": machine.Do,
			"":   machine.Check,
		})
	})
}
