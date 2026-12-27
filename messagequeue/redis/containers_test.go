package redis

import (
	"testing"
	"time"

	"github.com/primandproper/primitives-go/v3/identifiers"
	"github.com/primandproper/primitives-go/v3/messagequeue"
	"github.com/primandproper/primitives-go/v3/messagequeue/internal/mqtest"
	"github.com/primandproper/primitives-go/v3/observability/tracing"
	"github.com/primandproper/primitives-go/v3/testutils/containers/redistest"

	goredis "github.com/redis/go-redis/v9"
	"github.com/shoenig/test"
	"github.com/shoenig/test/must"
	"github.com/shoenig/test/wait"
)

func TestRedis_Container(T *testing.T) {
	T.Parallel()

	address := redistest.Address(T, redistest.Start(T))
	cfg := Config{QueueAddresses: []string{address}}

	consumers := func(t *testing.T, tp tracing.Provider) messagequeue.ConsumerProvider {
		t.Helper()

		provider, err := NewRedisConsumerProvider(t.Context(), cfg, WithTracerProvider(tp))
		must.NoError(t, err)
		t.Cleanup(provider.Close)

		return provider
	}

	mqtest.Run(T, &mqtest.Backend{
		FirstAttempt: 1,
		Consumers:    consumers,
		Publishers: func(t *testing.T, tp tracing.Provider) messagequeue.PublisherProvider {
			t.Helper()

			provider, err := NewRedisPublisherProvider(t.Context(), cfg, WithTracerProvider(tp))
			must.NoError(t, err)
			t.Cleanup(provider.Close)

			return provider
		},
		NewTopic: func(*testing.T) string { return "topic-" + identifiers.New() },
	})

	T.Run("closing a consumer that never consumed unsubscribes it", func(t *testing.T) {
		t.Parallel()

		client := goredis.NewClient(&goredis.Options{Addr: address})
		t.Cleanup(func() { _ = client.Close() })

		topic := "topic-" + identifiers.New()

		consumer, err := consumers(t, nil).NewConsumer(t.Context(), topic, nil)
		must.NoError(t, err)
		test.EqOp(t, int64(1), client.PubSubNumSub(t.Context(), topic).Val()[topic])

		must.NoError(t, consumer.Close(t.Context()))

		// The server drops the subscriber when it notices the closed connection,
		// which may be after Close has returned.
		test.Wait(t, wait.InitialSuccess(
			wait.BoolFunc(func() bool {
				count, countErr := client.PubSubNumSub(t.Context(), topic).Result()

				return countErr == nil && count[topic] == 0
			}),
			wait.Timeout(5*time.Second),
			wait.Gap(10*time.Millisecond),
		))
	})
}
