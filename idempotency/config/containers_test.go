package idempotencycfg

import (
	"context"
	"fmt"
	"testing"
	"time"

	cachecfg "github.com/primandproper/primitives-go/v3/cache/config"
	cacheredis "github.com/primandproper/primitives-go/v3/cache/redis"
	distributedlockcfg "github.com/primandproper/primitives-go/v3/distributedlock/config"
	redislock "github.com/primandproper/primitives-go/v3/distributedlock/redis"
	"github.com/primandproper/primitives-go/v3/idempotency"
	"github.com/primandproper/primitives-go/v3/testutils/containers/redistest"

	"github.com/redis/go-redis/v9"
	"github.com/shoenig/test"
	"github.com/shoenig/test/must"
)

// Clients choose idempotency keys, so anything a request leaves in Redis without
// a TTL accumulates for as long as the instance lives.
func TestNewManager_Redis_LeavesNothingPermanent(t *testing.T) {
	t.Parallel()

	const requests = 50

	ctx := t.Context()
	address := redistest.Address(t, redistest.Start(t))

	m, err := NewManager[string](ctx, &Config{
		Cache: cachecfg.Config{
			Provider: cachecfg.ProviderRedis,
			Redis:    &cacheredis.Config{Addresses: []string{address}},
		},
		Lock: distributedlockcfg.Config{
			Provider: distributedlockcfg.RedisProvider,
			Redis:    &redislock.Config{Addresses: []string{address}},
		},
	}, nil)
	must.NoError(t, err)
	t.Cleanup(func() { _ = m.Close() })

	for i := range requests {
		_, err = m.Do(ctx, idempotency.Key(fmt.Sprintf("key-%d", i)), "fingerprint", func(context.Context) (*string, error) {
			return new("done"), nil
		})
		must.NoError(t, err)
	}

	direct := redis.NewClient(&redis.Options{Addr: address})
	t.Cleanup(func() { _ = direct.Close() })

	left, err := direct.Keys(ctx, "*").Result()
	must.NoError(t, err)
	// The records themselves, and nothing else.
	test.SliceLen(t, requests, left)

	for _, key := range left {
		ttl, ttlErr := direct.PTTL(ctx, key).Result()
		must.NoError(t, ttlErr)
		// Redis reports a key without a TTL as negative.
		test.Greater(t, time.Duration(0), ttl, test.Sprintf("key %q has no TTL", key))
	}
}
