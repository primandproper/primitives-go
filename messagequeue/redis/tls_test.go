package redis

import (
	"context"
	"testing"
	"time"

	"github.com/primandproper/primitives-go/v3/config"
	"github.com/primandproper/primitives-go/v3/internal/testcerts"
	"github.com/primandproper/primitives-go/v3/messagequeue"
	"github.com/primandproper/primitives-go/v3/testutils/containers"
	"github.com/primandproper/primitives-go/v3/testutils/containers/redistest"

	"github.com/shoenig/test"
	"github.com/shoenig/test/must"
)

// checkRoundTrip publishes with cfg and waits for a consumer built with it to be
// handed the message.
func checkRoundTrip(t *testing.T, cfg *Config) {
	t.Helper()

	consumers, err := NewRedisConsumerProvider(t.Context(), *cfg)
	must.NoError(t, err)
	t.Cleanup(consumers.Close)

	publishers, err := NewRedisPublisherProvider(t.Context(), *cfg)
	must.NoError(t, err)
	t.Cleanup(publishers.Close)

	received := make(chan string, 1)
	consumer, err := consumers.NewConsumer(t.Context(), "topic", func(_ context.Context, msg messagequeue.Message) error {
		received <- string(msg.Body)

		return nil
	})
	must.NoError(t, err)

	go func() { _ = consumer.Consume(t.Context()) }()

	publisher, err := publishers.NewPublisher(t.Context(), "topic")
	must.NoError(t, err)
	must.NoError(t, publisher.Publish(t.Context(), []byte("hello")))

	select {
	case body := <-received:
		test.EqOp(t, "hello", body)
	case <-time.After(30 * time.Second):
		t.Fatal("the message never arrived")
	}

	must.NoError(t, consumer.Close(t.Context()))
}

func TestRedis_Container_TLS(T *testing.T) {
	T.Parallel()
	containers.SkipIfNotRunning(T)

	certs := testcerts.New(T)
	address := redistest.Address(T, redistest.Start(T, redistest.WithTLS(certs.Certificate, certs.Key)))
	trusted := config.ClientTLS{Enabled: true, CAFile: certs.CAFile}

	T.Run("round trips with TLS", func(t *testing.T) {
		t.Parallel()

		checkRoundTrip(t, &Config{QueueAddresses: []string{address}, TLS: trusted})
	})

	for name, settings := range map[string]config.ClientTLS{
		"without TLS":                      {},
		"without trusting the server's CA": {Enabled: true},
	} {
		T.Run("fails "+name, func(t *testing.T) {
			t.Parallel()

			cfg := Config{QueueAddresses: []string{address}, TLS: settings}

			publishers, err := NewRedisPublisherProvider(t.Context(), cfg)
			must.NoError(t, err)
			t.Cleanup(publishers.Close)
			test.Error(t, publishers.Ping(t.Context()))

			consumers, err := NewRedisConsumerProvider(t.Context(), cfg)
			must.NoError(t, err)
			t.Cleanup(consumers.Close)

			_, err = consumers.NewConsumer(t.Context(), "topic", nil)
			test.Error(t, err)
		})
	}
}

func TestRedis_Container_Cluster(t *testing.T) {
	t.Parallel()

	checkRoundTrip(t, &Config{QueueAddresses: redistest.StartCluster(t)[:1], Cluster: true})
}
