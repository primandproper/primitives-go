package kafka

import (
	"context"
	"fmt"
	"net"
	"slices"
	"strconv"
	"testing"
	"time"

	"github.com/primandproper/primitives-go/v3/identifiers"
	"github.com/primandproper/primitives-go/v3/messagequeue"
	"github.com/primandproper/primitives-go/v3/messagequeue/internal/mqtest"
	"github.com/primandproper/primitives-go/v3/observability/tracing"
	"github.com/primandproper/primitives-go/v3/testutils/containers"

	"github.com/segmentio/kafka-go"
	"github.com/shoenig/test/must"
	testwait "github.com/shoenig/test/wait"
	"github.com/testcontainers/testcontainers-go"
	"github.com/testcontainers/testcontainers-go/wait"
)

const kafkaImage = "apache/kafka-native:4.0.0"

type kafkaContainer struct {
	testcontainers.Container

	broker string
}

// startKafka runs a single-node broker. Kafka tells its clients which address to
// use, so the host port has to be known before the container exists. It is free
// when it is picked, and a lost race for it is retried with another by
// containers.Run.
func startKafka(ctx context.Context) (*kafkaContainer, error) {
	listener, err := (&net.ListenConfig{}).Listen(ctx, "tcp", "127.0.0.1:0")
	if err != nil {
		return nil, err
	}

	port := listener.Addr().(*net.TCPAddr).Port
	if err = listener.Close(); err != nil {
		return nil, err
	}

	broker := net.JoinHostPort("127.0.0.1", strconv.Itoa(port))

	c, err := testcontainers.GenericContainer(ctx, testcontainers.GenericContainerRequest{
		Started:      true,
		Image:        kafkaImage,
		ExposedPorts: []string{broker + ":9092/tcp"},
		Env: map[string]string{
			"KAFKA_NODE_ID":                                  "1",
			"KAFKA_PROCESS_ROLES":                            "broker,controller",
			"KAFKA_LISTENERS":                                "PLAINTEXT://:9092,CONTROLLER://:9093",
			"KAFKA_ADVERTISED_LISTENERS":                     "PLAINTEXT://" + broker,
			"KAFKA_LISTENER_SECURITY_PROTOCOL_MAP":           "PLAINTEXT:PLAINTEXT,CONTROLLER:PLAINTEXT",
			"KAFKA_CONTROLLER_LISTENER_NAMES":                "CONTROLLER",
			"KAFKA_CONTROLLER_QUORUM_VOTERS":                 "1@localhost:9093",
			"KAFKA_OFFSETS_TOPIC_REPLICATION_FACTOR":         "1",
			"KAFKA_TRANSACTION_STATE_LOG_REPLICATION_FACTOR": "1",
			"KAFKA_TRANSACTION_STATE_LOG_MIN_ISR":            "1",
			"KAFKA_GROUP_INITIAL_REBALANCE_DELAY_MS":         "0",
		},
		WaitingFor: wait.ForLog("Kafka Server started"),
	})
	if err != nil {
		return nil, err
	}

	return &kafkaContainer{Container: c, broker: broker}, nil
}

func TestKafka_Container(T *testing.T) {
	T.Parallel()

	containers.Run(T, startKafka, func(_ context.Context, c *kafkaContainer) {
		cfg := Config{Brokers: []string{c.broker}, GroupID: "test-group"}

		mqtest.Run(T, &mqtest.Backend{
			OrderingKeys: true,
			Redelivers:   true,
			StopsOnError: true,
			Publishers: func(t *testing.T, tp tracing.Provider) messagequeue.PublisherProvider {
				t.Helper()

				provider := NewKafkaPublisherProvider(cfg, WithTracerProvider(tp))
				t.Cleanup(provider.Close)

				return provider
			},
			Consumers: func(t *testing.T, tp tracing.Provider) messagequeue.ConsumerProvider {
				t.Helper()

				// A group each, as separate services would have: members of one
				// group rebalance whenever any of them joins.
				own := cfg
				own.GroupID = "group-" + identifiers.New()

				return NewKafkaConsumerProvider(own, WithTracerProvider(tp))
			},
			NewTopic: func(t *testing.T) string {
				t.Helper()

				topic := fmt.Sprintf("topic-%s", identifiers.New())

				conn, err := kafka.DialContext(t.Context(), "tcp", c.broker)
				must.NoError(t, err)
				t.Cleanup(func() { _ = conn.Close() })

				must.NoError(t, conn.CreateTopics(kafka.TopicConfig{Topic: topic, NumPartitions: 8, ReplicationFactor: 1}))

				// Creating a topic returns before it can be used, and writers go
				// by the metadata this client's transport shares with them.
				client := &kafka.Client{Addr: kafka.TCP(c.broker)}

				must.Wait(t, testwait.InitialSuccess(
					testwait.BoolFunc(func() bool {
						meta, metaErr := client.Metadata(t.Context(), &kafka.MetadataRequest{Topics: []string{topic}})
						if metaErr != nil || len(meta.Topics) != 1 || meta.Topics[0].Error != nil {
							return false
						}

						return len(meta.Topics[0].Partitions) == 8 && !slices.ContainsFunc(meta.Topics[0].Partitions, func(p kafka.Partition) bool {
							return p.Error != nil || p.Leader.Host == ""
						})
					}),
					testwait.Timeout(30*time.Second),
					testwait.Gap(50*time.Millisecond),
				))

				return topic
			},
		})
	})
}
