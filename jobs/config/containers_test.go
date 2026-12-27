package jobscfg

import (
	"context"
	"strings"
	"testing"
	"time"

	"github.com/primandproper/primitives-go/v3/jobs"
	messagequeuecfg "github.com/primandproper/primitives-go/v3/messagequeue/config"
	mqredis "github.com/primandproper/primitives-go/v3/messagequeue/redis"
	"github.com/primandproper/primitives-go/v3/testutils/containers/redistest"

	"github.com/redis/go-redis/v9"
	"github.com/shoenig/test/must"
	"github.com/shoenig/test/wait"
)

// The caller never sees the provider NewPool builds, so nobody but the Pool can
// close the broker client behind it.
func TestNewPool_Redis_Container(t *testing.T) {
	t.Parallel()

	address := redistest.Address(t, redistest.Start(t))

	direct := redis.NewClient(&redis.Options{Addr: address})
	t.Cleanup(func() { _ = direct.Close() })

	connections := func() int {
		list, err := direct.ClientList(t.Context()).Result()
		must.NoError(t, err)

		return strings.Count(strings.TrimSpace(list), "\n") + 1
	}

	before := connections()

	pool, err := NewPool(t.Context(), &PoolConfig{
		Pool: jobs.PoolConfig{Topic: "orders"},
		Queue: messagequeuecfg.Config{Consumer: messagequeuecfg.MessageQueueConfig{
			Provider: messagequeuecfg.ProviderRedis,
			Redis:    mqredis.Config{QueueAddresses: []string{address}},
		}},
	}, func(context.Context, []byte) error { return nil })
	must.NoError(t, err)
	must.Greater(t, before, connections())

	go pool.Run()

	must.NoError(t, pool.Close(t.Context()))
	must.Wait(t, wait.InitialSuccess(
		wait.BoolFunc(func() bool { return connections() == before }),
		wait.Timeout(10*time.Second),
		wait.Gap(20*time.Millisecond),
	))
}
