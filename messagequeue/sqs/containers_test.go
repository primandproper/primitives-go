package sqs

import (
	"context"
	"fmt"
	"testing"

	"github.com/primandproper/primitives-go/v3/identifiers"
	"github.com/primandproper/primitives-go/v3/messagequeue"
	"github.com/primandproper/primitives-go/v3/messagequeue/internal/mqtest"
	"github.com/primandproper/primitives-go/v3/observability/tracing"
	"github.com/primandproper/primitives-go/v3/testutils/containers"

	"github.com/aws/aws-sdk-go-v2/aws"
	"github.com/aws/aws-sdk-go-v2/service/sqs"
	"github.com/aws/aws-sdk-go-v2/service/sqs/types"
	"github.com/shoenig/test/must"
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
	})
}
