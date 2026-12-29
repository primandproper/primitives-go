package pubsub

import (
	"context"
	"errors"
	"fmt"
	"net"
	"slices"
	"sync"
	"testing"
	"time"

	"github.com/primandproper/primitives-go/v3/identifiers"
	"github.com/primandproper/primitives-go/v3/messagequeue"
	"github.com/primandproper/primitives-go/v3/messagequeue/internal/mqtest"
	loggingnoop "github.com/primandproper/primitives-go/v3/observability/logging/noop"
	"github.com/primandproper/primitives-go/v3/observability/metrics"
	metricsmock "github.com/primandproper/primitives-go/v3/observability/metrics/mock"
	"github.com/primandproper/primitives-go/v3/observability/tracing"
	tracingnoop "github.com/primandproper/primitives-go/v3/observability/tracing/noop"
	"github.com/primandproper/primitives-go/v3/random"
	"github.com/primandproper/primitives-go/v3/testutils/containers"

	"cloud.google.com/go/pubsub/v2"
	"cloud.google.com/go/pubsub/v2/apiv1/pubsubpb"
	"github.com/shoenig/test"
	"github.com/shoenig/test/must"
	tcpubsub "github.com/testcontainers/testcontainers-go/modules/gcloud/pubsub"
	"go.opentelemetry.io/otel/metric"
	metricnoop "go.opentelemetry.io/otel/metric/noop"
	"google.golang.org/api/option"
	"google.golang.org/grpc"
	"google.golang.org/grpc/codes"
	"google.golang.org/grpc/credentials/insecure"
	"google.golang.org/grpc/status"
)

const pubsubEmulatorImage = "gcr.io/google.com/cloudsdktool/cloud-sdk:emulators"

type pubsubTestInfra struct {
	// client is the suite's own, for provisioning topics and subscriptions and
	// for publishing around the provider under test. Providers build their own.
	client    *pubsub.Client
	projectID string
	endpoint  string
}

// runWithContainerBackedPubSub boots a single Pub/Sub emulator container and
// hands the suite a client + project ID that all of its subtests share. Subtests
// call (*pubsubTestInfra).newTopic for a unique topic + subscription inside that
// shared project, and build providers with newPublisherProvider and
// newConsumerProvider, which point each provider's own client at the emulator.
// containers.Run owns the container, so it outlives the parallel subtests the
// closure registers.
func runWithContainerBackedPubSub(tb testing.TB, fn func(infra *pubsubTestInfra)) {
	tb.Helper()

	randomID, err := random.GenerateHexEncodedString(tb.Context(), 8)
	must.NoError(tb, err)
	projectID := "project-" + randomID

	containers.Run(tb,
		func(ctx context.Context) (*tcpubsub.Container, error) {
			return tcpubsub.Run(ctx, pubsubEmulatorImage, tcpubsub.WithProjectID(projectID))
		},
		func(ctx context.Context, container *tcpubsub.Container) {
			conn, connErr := grpc.NewClient(container.URI(), grpc.WithTransportCredentials(insecure.NewCredentials()))
			must.NoError(tb, connErr)
			must.NotNil(tb, conn)
			tb.Cleanup(func() { _ = conn.Close() })

			client, clientErr := pubsub.NewClient(ctx, projectID, option.WithGRPCConn(conn))
			must.NoError(tb, clientErr)
			must.NotNil(tb, client)
			tb.Cleanup(func() { _ = client.Close() })

			fn(&pubsubTestInfra{client: client, projectID: projectID, endpoint: container.URI()})
		},
	)
}

// newPublisherProvider builds a PublisherProvider whose client talks to the
// emulator, and closes it when the test ends.
func (i *pubsubTestInfra) newPublisherProvider(t *testing.T, opts ...Option) *PublisherProvider {
	t.Helper()

	provider, err := NewPubSubPublisherProvider(t.Context(), Config{ProjectID: i.projectID}, append(opts, emulatorClientOptions(i.endpoint))...)
	must.NoError(t, err)
	must.NotNil(t, provider)
	t.Cleanup(provider.Close)

	return provider
}

// newConsumerProvider builds a ConsumerProvider whose client talks to the
// emulator, and closes it when the test ends.
func (i *pubsubTestInfra) newConsumerProvider(t *testing.T, opts ...Option) *ConsumerProvider {
	t.Helper()

	provider, err := NewPubSubConsumerProvider(t.Context(), Config{ProjectID: i.projectID}, append(opts, emulatorClientOptions(i.endpoint))...)
	must.NoError(t, err)
	must.NotNil(t, provider)
	t.Cleanup(provider.Close)

	return provider
}

// newTopic creates a fresh topic + subscription with a unique name inside the
// shared project and returns the fully qualified topic name. The subscription
// name is derived via subscriptionNameForTopic so that consumer.Consume can
// resolve it without extra plumbing.
func (i *pubsubTestInfra) newTopic(t *testing.T) string {
	t.Helper()

	ctx := t.Context()

	topicName := fmt.Sprintf("projects/%s/topics/topic-%s", i.projectID, identifiers.New())

	pubSubTopic, err := i.client.TopicAdminClient.CreateTopic(ctx, &pubsubpb.Topic{Name: topicName})
	must.NoError(t, err)
	must.NotNil(t, pubSubTopic)

	subscription, err := i.client.SubscriptionAdminClient.CreateSubscription(ctx, &pubsubpb.Subscription{
		Name:  subscriptionNameForTopic(i.projectID, pubSubTopic.GetName()),
		Topic: pubSubTopic.GetName(),
		// Ordered delivery and the attempt count are both the subscription's to
		// grant; the second comes with a dead-letter policy.
		EnableMessageOrdering: true,
		DeadLetterPolicy: &pubsubpb.DeadLetterPolicy{
			DeadLetterTopic:     pubSubTopic.GetName(),
			MaxDeliveryAttempts: 100,
		},
	})
	must.NoError(t, err)
	must.NotNil(t, subscription)

	return pubSubTopic.GetName()
}

func TestSubscriptionNameForTopic(T *testing.T) {
	T.Parallel()

	T.Run("fully qualified topic", func(t *testing.T) {
		t.Parallel()

		result := subscriptionNameForTopic("my-project", "projects/my-project/topics/my-topic")
		test.EqOp(t, "projects/my-project/subscriptions/my-topic", result)
	})

	T.Run("short topic name is qualified with the project", func(t *testing.T) {
		t.Parallel()

		result := subscriptionNameForTopic("my-project", "my-topic")
		test.EqOp(t, "projects/my-project/subscriptions/my-topic", result)
	})
}

// recordingSubscriber is a Pub/Sub server that knows no subscriptions and records
// which methods it was asked for.
type recordingSubscriber struct {
	pubsubpb.UnimplementedSubscriberServer

	methods []string
	mu      sync.Mutex
}

func (r *recordingSubscriber) record(method string) {
	r.mu.Lock()
	defer r.mu.Unlock()
	r.methods = append(r.methods, method)
}

func (r *recordingSubscriber) called() []string {
	r.mu.Lock()
	defer r.mu.Unlock()

	return slices.Clone(r.methods)
}

// start serves r and returns the options that point a provider at it.
func (r *recordingSubscriber) start(t *testing.T) Option {
	t.Helper()

	listener, err := (&net.ListenConfig{}).Listen(t.Context(), "tcp", "127.0.0.1:0")
	must.NoError(t, err)

	server := grpc.NewServer(
		grpc.UnaryInterceptor(func(_ context.Context, _ any, info *grpc.UnaryServerInfo, _ grpc.UnaryHandler) (any, error) {
			r.record(info.FullMethod)

			return nil, status.Error(codes.PermissionDenied, "not allowed")
		}),
		grpc.StreamInterceptor(func(_ any, _ grpc.ServerStream, info *grpc.StreamServerInfo, _ grpc.StreamHandler) error {
			r.record(info.FullMethod)

			return status.Error(codes.NotFound, "no such subscription")
		}),
	)
	pubsubpb.RegisterSubscriberServer(server, r)

	go func() { _ = server.Serve(listener) }()

	t.Cleanup(server.Stop)

	return emulatorClientOptions(listener.Addr().String())
}

func TestPubSubConsumer_Consume(T *testing.T) {
	T.Parallel()

	T.Run("returns why the subscription cannot be consumed, without looking it up", func(t *testing.T) {
		t.Parallel()

		server := &recordingSubscriber{}

		provider, err := NewPubSubConsumerProvider(t.Context(), Config{ProjectID: "test-project"}, server.start(t))
		must.NoError(t, err)
		t.Cleanup(provider.Close)

		consumer, err := provider.NewConsumer(t.Context(), "mistyped", nil)
		must.NoError(t, err)

		ctx, cancel := context.WithTimeout(t.Context(), 10*time.Second)
		defer cancel()

		err = consumer.Consume(ctx)
		test.EqOp(t, codes.NotFound, status.Code(errors.Unwrap(err)))
		test.ErrorContains(t, err, "projects/test-project/subscriptions/mistyped")

		// GetSubscription needs a permission roles/pubsub.subscriber lacks.
		must.SliceNotEmpty(t, server.called())
		for _, method := range server.called() {
			test.StrHasSuffix(t, "/StreamingPull", method)
		}
	})

	T.Run("returns its context's error", func(t *testing.T) {
		t.Parallel()

		provider, err := NewPubSubConsumerProvider(t.Context(), Config{ProjectID: "test-project"}, offlineClientOptions())
		must.NoError(t, err)
		t.Cleanup(provider.Close)

		consumer, err := provider.NewConsumer(t.Context(), "some-topic", nil)
		must.NoError(t, err)

		ctx, cancel := context.WithCancel(t.Context())
		cancel()

		test.ErrorIs(t, consumer.Consume(ctx), context.Canceled)
	})
}

func TestBuildPubSubConsumer(T *testing.T) {
	T.Parallel()

	T.Run("returns error when NewInt64Counter fails", func(t *testing.T) {
		t.Parallel()

		mp := &metricsmock.ProviderMock{
			NewInt64CounterFunc: func(string, ...metric.Int64CounterOption) (metrics.Int64Counter, error) {
				return metricnoop.Int64Counter{}, errors.New("forced error")
			},
		}

		actual, err := buildPubSubConsumer(loggingnoop.NewLogger(), tracingnoop.NewTracerProvider(), mp, nil, "t", "s", nil, &messagequeue.ConsumerOptions{}, nil)
		test.Error(t, err)
		test.Nil(t, actual)
		test.SliceLen(t, 1, mp.NewInt64CounterCalls())
	})
}

func TestNewPubSubConsumerProvider(T *testing.T) {
	T.Parallel()

	T.Run("standard", func(t *testing.T) {
		t.Parallel()

		provider, err := NewPubSubConsumerProvider(t.Context(), Config{ProjectID: "test-project"}, offlineClientOptions())
		must.NoError(t, err)
		must.NotNil(t, provider)
		t.Cleanup(provider.Close)

		test.EqOp(t, "test-project", provider.pubsubClient.Project())
	})

	T.Run("without a project ID", func(t *testing.T) {
		t.Parallel()

		provider, err := NewPubSubConsumerProvider(t.Context(), Config{}, offlineClientOptions())
		test.Error(t, err)
		test.Nil(t, provider)
	})
}

func TestConsumerProvider_Close(T *testing.T) {
	T.Parallel()

	T.Run("closes the client the provider built", func(t *testing.T) {
		t.Parallel()

		provider, err := NewPubSubConsumerProvider(t.Context(), Config{ProjectID: "test-project"}, offlineClientOptions())
		must.NoError(t, err)

		provider.Close()

		assertClientClosed(t, provider.pubsubClient)
	})
}

func TestPubSubConsumerProvider_NewConsumer(T *testing.T) {
	T.Parallel()

	T.Run("rejects a second consumer for a topic, however it is spelled", func(t *testing.T) {
		t.Parallel()

		provider, err := NewPubSubConsumerProvider(t.Context(), Config{ProjectID: "test-project"}, offlineClientOptions())
		must.NoError(t, err)
		t.Cleanup(provider.Close)

		first, err := provider.NewConsumer(t.Context(), "orders", nil)
		must.NoError(t, err)

		second, err := provider.NewConsumer(t.Context(), "projects/test-project/topics/orders", nil)
		test.ErrorIs(t, err, messagequeue.ErrConsumerAlreadyRegistered)
		test.Nil(t, second)

		must.NoError(t, first.Close(t.Context()))

		_, err = provider.NewConsumer(t.Context(), "orders", nil)
		test.NoError(t, err)
	})

	T.Run("returns error for an invalid concurrency", func(t *testing.T) {
		t.Parallel()

		provider, err := NewPubSubConsumerProvider(t.Context(), Config{ProjectID: "test-project"}, offlineClientOptions())
		must.NoError(t, err)
		t.Cleanup(provider.Close)

		consumer, err := provider.NewConsumer(t.Context(), "orders", nil, messagequeue.WithConcurrency(0))
		test.Nil(t, consumer)
		test.ErrorIs(t, err, messagequeue.ErrInvalidConcurrency)
	})

	T.Run("returns error for empty topic", func(t *testing.T) {
		t.Parallel()

		provider, err := NewPubSubConsumerProvider(t.Context(), Config{ProjectID: "test-project"}, offlineClientOptions())
		must.NoError(t, err)
		t.Cleanup(provider.Close)

		consumer, err := provider.NewConsumer(t.Context(), "", func(context.Context, messagequeue.Message) error { return nil })
		test.Nil(t, consumer)
		test.ErrorIs(t, err, messagequeue.ErrEmptyTopicName)
	})
}

// TestPubSub_Container holds every pubsub consumer subtest that needs a real
// emulator container. They all share one container so we pay the pull/start cost
// once per package run, mirroring the qdrant/pgvector pattern. Each subtest
// creates its own topic + subscription via infra.newTopic to stay isolated.
func TestPubSub_Container(T *testing.T) {
	T.Parallel()

	runWithContainerBackedPubSub(T, func(infra *pubsubTestInfra) {
		mqtest.Run(T, &mqtest.Backend{
			FirstAttempt: 1,
			OrderingKeys: true,
			Redelivers:   true,
			NewTopic:     infra.newTopic,
			Publishers: func(t *testing.T, tp tracing.Provider) messagequeue.PublisherProvider {
				t.Helper()

				return infra.newPublisherProvider(t, WithTracerProvider(tp))
			},
			Consumers: func(t *testing.T, tp tracing.Provider) messagequeue.ConsumerProvider {
				t.Helper()

				return infra.newConsumerProvider(t, WithTracerProvider(tp))
			},
		})
	})
}
