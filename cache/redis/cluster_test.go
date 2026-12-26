package redis

import (
	"context"
	"errors"
	"fmt"
	"strings"
	"sync"
	"sync/atomic"
	"testing"
	"time"

	"github.com/primandproper/primitives-go/v3/cache/redis/slots"
	"github.com/primandproper/primitives-go/v3/testutils/containers"
	"github.com/primandproper/primitives-go/v3/testutils/containers/redistest"

	"github.com/redis/go-redis/v9"
	"github.com/shoenig/test"
	"github.com/shoenig/test/must"
)

const (
	clusterMasters = 3
	totalSlots     = 16384
)

// slotRange is the inclusive range of slots master n of clusterMasters owns.
func slotRange(n int) (first, last int) {
	return n * totalSlots / clusterMasters, (n+1)*totalSlots/clusterMasters - 1
}

// newTestClusterClient builds a real cluster client over one master per address,
// told its topology rather than asking for it: the addresses a containerized
// node would advertise are not reachable from the host.
func newTestClusterClient(t *testing.T, addrs []string) *redis.ClusterClient {
	t.Helper()

	client := redis.NewClusterClient(&redis.ClusterOptions{
		ClusterSlots: func(context.Context) ([]redis.ClusterSlot, error) {
			topology := make([]redis.ClusterSlot, len(addrs))
			for n, addr := range addrs {
				first, last := slotRange(n)
				topology[n] = redis.ClusterSlot{Start: first, End: last, Nodes: []redis.ClusterNode{{Addr: addr}}}
			}

			return topology, nil
		},
	})
	t.Cleanup(func() { _ = client.Close() })

	return client
}

// buildClusterImpl builds a namespaced cache over client.
func buildClusterImpl(t *testing.T, client *redis.ClusterClient) *Cache[example] {
	t.Helper()

	impl, _, cb, _ := buildTestImpl(t)
	impl.client = client
	impl.isCluster = true
	impl.namespace = "ns:"

	cb.CannotProceedFunc = func() bool { return false }
	cb.SucceededFunc = func() {}
	cb.FailedFunc = func() {}

	return impl
}

// roundTripHook counts the round trips made to individual nodes. Installed on
// each node's client rather than on the cluster client, it sees a pipeline once
// per node it was split across.
type roundTripHook struct {
	count atomic.Int64
}

func (h *roundTripHook) DialHook(next redis.DialHook) redis.DialHook { return next }

func (h *roundTripHook) ProcessHook(next redis.ProcessHook) redis.ProcessHook {
	return func(ctx context.Context, cmd redis.Cmder) error {
		h.count.Add(1)

		return next(ctx, cmd)
	}
}

func (h *roundTripHook) ProcessPipelineHook(next redis.ProcessPipelineHook) redis.ProcessPipelineHook {
	return func(ctx context.Context, cmds []redis.Cmder) error {
		h.count.Add(1)

		return next(ctx, cmds)
	}
}

// fakeNode answers, without a network, the commands the cache sends to one
// master. Like a real one it refuses a command whose keys span slots.
type fakeNode struct {
	data map[string]string
	err  error
	mu   sync.Mutex
}

func (n *fakeNode) DialHook(next redis.DialHook) redis.DialHook { return next }

func (n *fakeNode) ProcessHook(redis.ProcessHook) redis.ProcessHook {
	return func(_ context.Context, cmd redis.Cmder) error { return n.answer(cmd) }
}

func (n *fakeNode) ProcessPipelineHook(redis.ProcessPipelineHook) redis.ProcessPipelineHook {
	return func(_ context.Context, cmds []redis.Cmder) error {
		var first error
		for _, cmd := range cmds {
			if err := n.answer(cmd); err != nil && first == nil {
				first = err
			}
		}

		return first
	}
}

func (n *fakeNode) answer(cmd redis.Cmder) error {
	n.mu.Lock()
	defer n.mu.Unlock()

	if n.err != nil {
		cmd.SetErr(n.err)

		return n.err
	}

	args := make([]string, len(cmd.Args()))
	for idx, arg := range cmd.Args() {
		args[idx] = fmt.Sprint(arg)
	}

	var keys []string

	switch cmd := cmd.(type) {
	case *redis.SliceCmd: // MGET key...
		keys = args[1:]
		values := make([]any, len(keys))
		for idx, key := range keys {
			if value, ok := n.data[key]; ok {
				values[idx] = value
			}
		}
		cmd.SetVal(values)
	case *redis.Cmd: // EVAL script numkeys key... ttl value...
		numKeys, ok := cmd.Args()[2].(int)
		if !ok {
			return fmt.Errorf("numkeys is %T", cmd.Args()[2])
		}
		keys = args[3 : 3+numKeys]
		for idx, key := range keys {
			n.data[key] = args[3+numKeys+1+idx]
		}
		cmd.SetVal(int64(numKeys))
	case *redis.IntCmd: // DEL key...
		keys = args[1:]
		var deleted int64
		for _, key := range keys {
			if _, ok := n.data[key]; ok {
				delete(n.data, key)
				deleted++
			}
		}
		cmd.SetVal(deleted)
	case *redis.ScanCmd: // SCAN cursor MATCH pattern COUNT n
		var page []string
		for key := range n.data {
			if strings.HasPrefix(key, strings.TrimSuffix(args[3], "*")) {
				page = append(page, key)
			}
		}
		cmd.SetVal(page, 0)
	default:
		return fmt.Errorf("fakeNode cannot answer %T", cmd)
	}

	for _, key := range keys {
		if slots.SlotForKey(key) != slots.SlotForKey(keys[0]) {
			err := errors.New("CROSSSLOT Keys in request don't hash to the same slot")
			cmd.SetErr(err)

			return err
		}
	}

	return nil
}

// fakeAddr names fake master n. It is not a loopback address because go-redis
// rewrites those in a topology.
func fakeAddr(n int) string {
	return fmt.Sprintf("192.0.2.%d:6379", n+1)
}

// newFakeCluster builds a cluster client whose masters are fakeNodes, keyed by
// address.
func newFakeCluster(t *testing.T) (client *redis.ClusterClient, trips *roundTripHook, nodes map[string]*fakeNode) {
	t.Helper()

	trips = &roundTripHook{}
	nodes = make(map[string]*fakeNode, clusterMasters)
	addrs := make([]string, clusterMasters)

	for n := range addrs {
		addrs[n] = fakeAddr(n)
		nodes[addrs[n]] = &fakeNode{data: map[string]string{}}
	}

	client = newTestClusterClient(t, addrs)
	client.OnNewNode(func(rdb *redis.Client) {
		// Hooks run in the order they are added, so the count comes first.
		rdb.AddHook(trips)
		rdb.AddHook(nodes[rdb.Options().Addr])
	})

	return client, trips, nodes
}

// checkClusterBatches drives every batched operation over keyCount unrelated
// keys and requires each to cost at most one round trip per master.
func checkClusterBatches(t *testing.T, impl *Cache[example], trips *roundTripHook) {
	t.Helper()

	const keyCount = 200

	ctx := t.Context()
	items := make(map[string]*example, keyCount)
	keys := make([]string, 0, keyCount)

	for idx := range keyCount {
		key := fmt.Sprintf("p:%d", idx)
		keys = append(keys, key)
		items[key] = &example{Name: key}
	}

	// Otherwise a command per slot would pass too.
	must.Greater(t, clusterMasters*10, len(groupBySlot(keys)))

	costs := func(op string, fn func() error) {
		t.Helper()

		before := trips.count.Load()
		must.NoError(t, fn())
		test.LessEq(t, int64(clusterMasters), trips.count.Load()-before, test.Sprintf("round trips made by %s", op))
	}

	costs("SetMany", func() error { return impl.SetMany(ctx, items) })

	var got map[string]*example

	costs("GetMany", func() (err error) {
		got, err = impl.GetMany(ctx, append([]string{"p:absent"}, keys...))

		return err
	})
	test.Eq(t, items, got)

	costs("DeleteMany", func() error { return impl.DeleteMany(ctx, keys[:50]) })

	got, err := impl.GetMany(ctx, keys)
	must.NoError(t, err)
	test.MapLen(t, keyCount-50, got)

	// One goroutine per master adds to the count, so under -race this also
	// checks that they do it safely.
	deleted, err := impl.deleteByPattern(ctx, impl.key("p:")+"*")
	must.NoError(t, err)
	test.EqOp(t, int64(keyCount-50), deleted)

	got, err = impl.GetMany(ctx, keys)
	must.NoError(t, err)
	test.MapEmpty(t, got)
}

func Test_Cache_Cluster_Unit(T *testing.T) {
	T.Parallel()

	T.Run("batches cost a round trip per master", func(t *testing.T) {
		t.Parallel()

		client, trips, _ := newFakeCluster(t)
		checkClusterBatches(t, buildClusterImpl(t, client), trips)
	})

	T.Run("one master failing fails the batch", func(t *testing.T) {
		t.Parallel()

		ctx := t.Context()
		boom := errors.New("ERR boom")

		client, _, nodes := newFakeCluster(t)
		nodes[fakeAddr(1)].err = boom

		impl := buildClusterImpl(t, client)

		items := map[string]*example{}
		keys := make([]string, 0, 50)
		for idx := range 50 {
			key := fmt.Sprintf("p:%d", idx)
			keys = append(keys, key)
			items[key] = &example{Name: key}
		}

		test.ErrorIs(t, impl.SetMany(ctx, items), boom)

		got, err := impl.GetMany(ctx, keys)
		test.ErrorIs(t, err, boom)
		test.Nil(t, got)

		test.ErrorIs(t, impl.DeleteMany(ctx, keys), boom)
	})
}

// startCluster brings up clusterMasters redis servers, each owning its share of
// the slots. They are never introduced to one another: the client is told the
// topology, and full coverage is waived so each serves the slots it has.
func startCluster(t *testing.T) []string {
	t.Helper()
	containers.SkipIfNotRunning(t)

	ctx := t.Context()
	addrs := make([]string, clusterMasters)
	nodes := make([]*redis.Client, clusterMasters)

	for n := range addrs {
		addrs[n] = redistest.Address(t, redistest.Start(t, redistest.WithClusterEnabled()))

		nodes[n] = redis.NewClient(&redis.Options{Addr: addrs[n]})
		t.Cleanup(func() { _ = nodes[n].Close() })

		first, last := slotRange(n)
		must.NoError(t, nodes[n].ConfigSet(ctx, "cluster-require-full-coverage", "no").Err())
		must.NoError(t, nodes[n].ClusterAddSlotsRange(ctx, first, last).Err())
	}

	// A node takes a moment to consider the cluster up once it has slots. Waited
	// for after all of them have theirs, so the waits overlap.
	for _, node := range nodes {
		var info string

		for range 100 {
			var err error

			info, err = node.ClusterInfo(ctx).Result()
			must.NoError(t, err)

			if strings.Contains(info, "cluster_state:ok") {
				break
			}

			time.Sleep(100 * time.Millisecond)
		}

		must.StrContains(t, info, "cluster_state:ok")
	}

	return addrs
}

func Test_Cache_Cluster_Container(t *testing.T) {
	t.Parallel()

	trips := &roundTripHook{}
	client := newTestClusterClient(t, startCluster(t))
	client.OnNewNode(func(rdb *redis.Client) { rdb.AddHook(trips) })

	impl := buildClusterImpl(t, client)

	// Connection setup goes through the same hooks as the commands do, so the
	// connections are made before anything is counted.
	must.NoError(t, client.ForEachMaster(t.Context(), func(ctx context.Context, master *redis.Client) error {
		return master.Ping(ctx).Err()
	}))

	checkClusterBatches(t, impl, trips)
}
