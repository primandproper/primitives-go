package sqs

import (
	"context"
	"fmt"
	"maps"
	"strconv"
	"sync"
	"testing"
	"time"

	platformconfig "github.com/primandproper/primitives-go/v3/config"
	"github.com/primandproper/primitives-go/v3/identifiers"
	"github.com/primandproper/primitives-go/v3/messagequeue"
	"github.com/primandproper/primitives-go/v3/messagequeue/internal/mqtest"
	"github.com/primandproper/primitives-go/v3/observability/tracing"
	"github.com/primandproper/primitives-go/v3/testutils/containers"

	"github.com/aws/aws-sdk-go-v2/aws"
	"github.com/aws/aws-sdk-go-v2/service/sqs"
	"github.com/aws/aws-sdk-go-v2/service/sqs/types"
	"github.com/shoenig/test"
	"github.com/shoenig/test/must"
	testwait "github.com/shoenig/test/wait"
	"github.com/testcontainers/testcontainers-go"
	"github.com/testcontainers/testcontainers-go/wait"
)

const elasticMQImage = "softwaremill/elasticmq-native:1.6.11"

func startElasticMQ(ctx context.Context) (testcontainers.Container, error) {
	return testcontainers.GenericContainer(ctx, testcontainers.GenericContainerRequest{
		Started:      true,
		Image:        elasticMQImage,
		ExposedPorts: []string{"9324/tcp"},
		WaitingFor:   wait.ForListeningPort("9324/tcp"),
	})
}

// batchSize is how many messages one receive returns.
const batchSize = DefaultMaxMessages

// tally counts the deliveries of each message, by ID.
type tally struct {
	seen map[string]int
	mu   sync.Mutex
}

func (c *tally) add(id string) {
	c.mu.Lock()
	defer c.mu.Unlock()

	if c.seen == nil {
		c.seen = map[string]int{}
	}

	c.seen[id]++
}

func (c *tally) counts() map[string]int {
	c.mu.Lock()
	defer c.mu.Unlock()

	return maps.Clone(c.seen)
}

// startConsumer consumes from a provider of its own until t ends.
func startConsumer(t *testing.T, cfg Config, queueURL string, handler messagequeue.Handler) {
	t.Helper()

	provider, err := NewSQSConsumerProvider(t.Context(), cfg)
	must.NoError(t, err)

	consumer, err := provider.NewConsumer(t.Context(), queueURL, handler)
	must.NoError(t, err)

	go func() { _ = consumer.Consume(context.Background()) }()

	t.Cleanup(func() { must.NoError(t, consumer.Close(context.Background())) })
}

// The AWS configuration is ambient, and t.Setenv rules out a parallel parent. The
// subtests are still parallel: containers.Run ties everything to T.
func TestSQS_Container(T *testing.T) {
	T.Setenv("AWS_REGION", "us-east-1")
	T.Setenv("AWS_ACCESS_KEY_ID", "test")
	T.Setenv("AWS_SECRET_ACCESS_KEY", "test")

	containers.Run(T, startElasticMQ, func(ctx context.Context, c testcontainers.Container) {
		endpoint, err := c.PortEndpoint(ctx, "9324/tcp", "http")
		must.NoError(T, err)

		cfg := Config{QueueAddress: endpoint}

		admin, err := NewSQSPublisherProvider(ctx, cfg)
		must.NoError(T, err)

		client, ok := admin.sqsClient.(*sqs.Client)
		must.True(T, ok)

		mqtest.Run(T, &mqtest.Backend{
			FirstAttempt: 1,
			OrderingKeys: true,
			Redelivers:   true,
			Publishers: func(t *testing.T, tp tracing.Provider) messagequeue.PublisherProvider {
				t.Helper()

				provider, provErr := NewSQSPublisherProvider(t.Context(), cfg, WithTracerProvider(tp))
				must.NoError(t, provErr)

				return provider
			},
			Consumers: func(t *testing.T, tp tracing.Provider) messagequeue.ConsumerProvider {
				t.Helper()

				provider, provErr := NewSQSConsumerProvider(t.Context(), cfg, WithTracerProvider(tp))
				must.NoError(t, provErr)

				return provider
			},
			NewTopic: func(t *testing.T) string {
				t.Helper()

				queue, createErr := client.CreateQueue(t.Context(), &sqs.CreateQueueInput{
					QueueName: aws.String(fmt.Sprintf("queue-%s.fifo", identifiers.New())),
					Attributes: map[string]string{
						string(types.QueueAttributeNameFifoQueue):                 "true",
						string(types.QueueAttributeNameContentBasedDeduplication): "true",
						// Short, because it is how long a redelivery takes.
						string(types.QueueAttributeNameVisibilityTimeout): "2",
					},
				})
				must.NoError(t, createErr)

				return aws.ToString(queue.QueueUrl)
			},
		})

		T.Run("visibility", func(t *testing.T) {
			t.Parallel()

			// newBatch is a standard queue holding ten messages.
			newBatch := func(t *testing.T, visibilityTimeout string) string {
				t.Helper()

				queue, createErr := client.CreateQueue(t.Context(), &sqs.CreateQueueInput{
					QueueName:  aws.String("queue-" + identifiers.New()),
					Attributes: map[string]string{string(types.QueueAttributeNameVisibilityTimeout): visibilityTimeout},
				})
				must.NoError(t, createErr)

				entries := make([]types.SendMessageBatchRequestEntry, batchSize)
				for i := range entries {
					entries[i] = types.SendMessageBatchRequestEntry{Id: aws.String(strconv.Itoa(i)), MessageBody: aws.String(strconv.Itoa(i))}
				}

				_, sendErr := client.SendMessageBatch(t.Context(), &sqs.SendMessageBatchInput{QueueUrl: queue.QueueUrl, Entries: entries})
				must.NoError(t, sendErr)

				return aws.ToString(queue.QueueUrl)
			}

			t.Run("a batch slower than the timeout is handled exactly once", func(t *testing.T) {
				t.Parallel()

				for name, consumerCfg := range map[string]Config{
					"the queue's timeout":  {QueueAddress: endpoint},
					"a configured timeout": {QueueAddress: endpoint, VisibilityTimeout: platformconfig.Duration(2 * time.Second)},
				} {
					t.Run(name, func(t *testing.T) {
						t.Parallel()

						queueTimeout := "2"
						if consumerCfg.VisibilityTimeout != 0 {
							// Hides nothing, so using it would fail the test.
							queueTimeout = "0"
						}

						handled := &tally{}
						queueURL := newBatch(t, queueTimeout)

						// Two replicas, as the second is who a lapsed message goes to.
						for range 2 {
							startConsumer(t, consumerCfg, queueURL, func(_ context.Context, msg messagequeue.Message) error {
								time.Sleep(600 * time.Millisecond)
								handled.add(msg.ID)

								return nil
							})
						}

						// Ten handlers in a row take 6s, and a lapse 2s more.
						time.Sleep(9 * time.Second)

						counts := handled.counts()
						test.MapLen(t, batchSize, counts)

						for id, count := range counts {
							test.EqOp(t, 1, count, test.Sprintf("message %s", id))
						}
					})
				}
			})

			t.Run("a consumer stopped partway through a batch leaves the rest to the next", func(t *testing.T) {
				t.Parallel()

				// Far longer than the test waits, so what is redelivered was
				// given back.
				queueURL := newBatch(t, "600")
				first, second := &tally{}, &tally{}

				provider, provErr := NewSQSConsumerProvider(t.Context(), cfg)
				must.NoError(t, provErr)

				consumeCtx, cancel := context.WithCancel(t.Context())

				// Ignores its context, and succeeds.
				consumer, consumerErr := provider.NewConsumer(t.Context(), queueURL, func(_ context.Context, msg messagequeue.Message) error {
					first.add(msg.ID)
					if len(first.counts()) == 2 {
						cancel()
					}

					return nil
				})
				must.NoError(t, consumerErr)

				test.ErrorIs(t, consumer.Consume(consumeCtx), context.Canceled)
				must.MapLen(t, 2, first.counts())

				startConsumer(t, cfg, queueURL, func(_ context.Context, msg messagequeue.Message) error {
					second.add(msg.ID)

					return nil
				})

				must.Wait(t, testwait.InitialSuccess(
					testwait.BoolFunc(func() bool { return len(second.counts()) == batchSize-2 }),
					testwait.Timeout(30*time.Second),
					testwait.Gap(50*time.Millisecond),
				))

				for id := range first.counts() {
					test.MapNotContainsKey(t, second.counts(), id)
				}

				// The first consumer's two are deleted, rather than still hidden.
				must.Wait(t, testwait.InitialSuccess(
					testwait.ErrorFunc(func() error {
						output, attrErr := client.GetQueueAttributes(t.Context(), &sqs.GetQueueAttributesInput{
							QueueUrl:       aws.String(queueURL),
							AttributeNames: []types.QueueAttributeName{types.QueueAttributeNameAll},
						})
						if attrErr != nil {
							return attrErr
						}

						visible := output.Attributes[string(types.QueueAttributeNameApproximateNumberOfMessages)]
						hidden := output.Attributes[string(types.QueueAttributeNameApproximateNumberOfMessagesNotVisible)]

						if visible != "0" || hidden != "0" {
							return fmt.Errorf("%s messages visible and %s hidden", visible, hidden)
						}

						return nil
					}),
					testwait.Timeout(10*time.Second),
					testwait.Gap(50*time.Millisecond),
				))
			})
		})
	})
}
