package pubsub

import (
	"context"
	"errors"
	"fmt"
	"net"
	"testing"
	"time"

	"github.com/primandproper/primitives-go/v3/identifiers"
	"github.com/primandproper/primitives-go/v3/messagequeue"
	"github.com/primandproper/primitives-go/v3/messagequeue/internal/mqmetrics"
	"github.com/primandproper/primitives-go/v3/observability"
	"github.com/primandproper/primitives-go/v3/observability/keys"
	loggingnoop "github.com/primandproper/primitives-go/v3/observability/logging/noop"
	"github.com/primandproper/primitives-go/v3/observability/metrics"
	metricsmock "github.com/primandproper/primitives-go/v3/observability/metrics/mock"
	tracingnoop "github.com/primandproper/primitives-go/v3/observability/tracing/noop"

	"cloud.google.com/go/pubsub/v2/apiv1/pubsubpb"
	"github.com/shoenig/test"
	"github.com/shoenig/test/must"
	"go.opentelemetry.io/otel/metric"
	metricnoop "go.opentelemetry.io/otel/metric/noop"
)

func TestBuildPubSubPublisher(T *testing.T) {
	T.Parallel()

	T.Run("standard", func(t *testing.T) {
		t.Parallel()

		publisher, err := buildPubSubPublisher(loggingnoop.NewLogger(), nil, tracingnoop.NewTracerProvider(), nil, "test-topic", nil)
		must.NoError(t, err)
		must.NotNil(t, publisher)
	})

	T.Run("returns error when first NewInt64Counter fails", func(t *testing.T) {
		t.Parallel()

		mp := &metricsmock.ProviderMock{
			NewInt64CounterFunc: func(name string, _ ...metric.Int64CounterOption) (metrics.Int64Counter, error) {
				if name == mqmetrics.MessagesPublished {
					return metricnoop.Int64Counter{}, errors.New("forced error")
				}
				t.Fatalf("unexpected NewInt64Counter call: %q", name)
				return nil, nil
			},
		}

		actual, err := buildPubSubPublisher(loggingnoop.NewLogger(), nil, tracingnoop.NewTracerProvider(), mp, "t", nil)
		test.Error(t, err)
		test.Nil(t, actual)
		test.SliceLen(t, 1, mp.NewInt64CounterCalls())
	})

	T.Run("returns error when second NewInt64Counter fails", func(t *testing.T) {
		t.Parallel()

		mp := &metricsmock.ProviderMock{
			NewInt64CounterFunc: func(name string, _ ...metric.Int64CounterOption) (metrics.Int64Counter, error) {
				switch name {
				case mqmetrics.MessagesPublished:
					return metricnoop.Int64Counter{}, nil
				case mqmetrics.PublishErrors:
					return metricnoop.Int64Counter{}, errors.New("forced error")
				}
				t.Fatalf("unexpected NewInt64Counter call: %q", name)
				return nil, nil
			},
		}

		actual, err := buildPubSubPublisher(loggingnoop.NewLogger(), nil, tracingnoop.NewTracerProvider(), mp, "t", nil)
		test.Error(t, err)
		test.Nil(t, actual)
		test.SliceLen(t, 2, mp.NewInt64CounterCalls())
	})

	T.Run("returns error when NewFloat64Histogram fails", func(t *testing.T) {
		t.Parallel()

		mp := &metricsmock.ProviderMock{
			NewInt64CounterFunc: func(string, ...metric.Int64CounterOption) (metrics.Int64Counter, error) {
				return metricnoop.Int64Counter{}, nil
			},
			NewFloat64HistogramFunc: func(string, ...metric.Float64HistogramOption) (metrics.Float64Histogram, error) {
				return metricnoop.Float64Histogram{}, errors.New("forced error")
			},
		}

		actual, err := buildPubSubPublisher(loggingnoop.NewLogger(), nil, tracingnoop.NewTracerProvider(), mp, "t", nil)
		test.Error(t, err)
		test.Nil(t, actual)
		test.SliceLen(t, 2, mp.NewInt64CounterCalls())
		test.SliceLen(t, 1, mp.NewFloat64HistogramCalls())
	})
}

func TestNewPubSubPublisherProvider(T *testing.T) {
	T.Parallel()

	T.Run("standard", func(t *testing.T) {
		t.Parallel()

		provider, err := NewPubSubPublisherProvider(t.Context(), Config{ProjectID: "test-project"}, offlineClientOptions())
		must.NoError(t, err)
		must.NotNil(t, provider)
		t.Cleanup(provider.Close)

		test.EqOp(t, "test-project", provider.projectID)
		test.EqOp(t, "test-project", provider.pubsubClient.Project())
	})

	T.Run("without a project ID", func(t *testing.T) {
		t.Parallel()

		provider, err := NewPubSubPublisherProvider(t.Context(), Config{}, offlineClientOptions())
		test.Error(t, err)
		test.Nil(t, provider)
	})
}

func TestPublisherProvider_Close(T *testing.T) {
	T.Parallel()

	T.Run("closes the client the provider built", func(t *testing.T) {
		t.Parallel()

		provider, err := NewPubSubPublisherProvider(t.Context(), Config{ProjectID: "test-project"}, offlineClientOptions())
		must.NoError(t, err)

		provider.Close()

		assertClientClosed(t, provider.pubsubClient)
	})
}

func TestPublisherProvider_Ping(T *testing.T) {
	T.Parallel()

	T.Run("standard", func(t *testing.T) {
		t.Parallel()

		p := &PublisherProvider{}
		test.NoError(t, p.Ping(t.Context()))
	})
}

func TestPublisherProvider_qualifyTopicName(T *testing.T) {
	T.Parallel()

	T.Run("already qualified", func(t *testing.T) {
		t.Parallel()

		p := &PublisherProvider{projectID: "my-project"}
		result := p.qualifyTopicName("projects/my-project/topics/my-topic")
		test.EqOp(t, "projects/my-project/topics/my-topic", result)
	})

	T.Run("unqualified", func(t *testing.T) {
		t.Parallel()

		p := &PublisherProvider{projectID: "my-project"}
		result := p.qualifyTopicName("my-topic")
		test.EqOp(t, "projects/my-project/topics/my-topic", result)
	})
}

func TestPublisherProvider_NewPublisher(T *testing.T) {
	T.Parallel()

	T.Run("with empty topic", func(t *testing.T) {
		t.Parallel()

		provider, err := NewPubSubPublisherProvider(t.Context(), Config{ProjectID: "test-project"}, offlineClientOptions())
		must.NoError(t, err)
		t.Cleanup(provider.Close)

		pub, err := provider.NewPublisher(t.Context(), "")
		test.Nil(t, pub)
		test.ErrorIs(t, err, messagequeue.ErrEmptyTopicName)
	})
}

// newBlackHole returns options pointing a provider at a server that accepts
// connections and never answers.
func newBlackHole(t *testing.T) Option {
	t.Helper()

	listener, err := (&net.ListenConfig{}).Listen(t.Context(), "tcp", "127.0.0.1:0")
	must.NoError(t, err)
	t.Cleanup(func() { _ = listener.Close() })

	return emulatorClientOptions(listener.Addr().String())
}

func TestPubSubPublisher_Publish_deadline(T *testing.T) {
	T.Parallel()

	for name, backend := range map[string]func(*testing.T) Option{
		"nothing listening": func(*testing.T) Option { return offlineClientOptions() },
		"nothing answering": newBlackHole,
	} {
		T.Run(name, func(t *testing.T) {
			t.Parallel()

			provider, err := NewPubSubPublisherProvider(t.Context(), Config{ProjectID: "test-project"}, backend(t))
			must.NoError(t, err)

			publisher, err := provider.NewPublisher(t.Context(), "orders")
			must.NoError(t, err)

			ctx, cancel := context.WithTimeout(t.Context(), time.Second)
			defer cancel()

			// The client's own timeout is a minute.
			startedAt := time.Now()
			test.ErrorIs(t, publisher.Publish(ctx, []byte("x")), context.DeadlineExceeded)
			test.Less(t, 3*time.Second, time.Since(startedAt))
		})
	}
}

// stubPublisher records which keys were resumed.
type stubPublisher struct {
	messagePublisher

	resumed chan string
}

func (s *stubPublisher) ResumePublish(key string) { s.resumed <- key }

// stubResult is a publish that fails when ready is closed.
type stubResult struct{ ready chan struct{} }

func (s *stubResult) Ready() <-chan struct{} { return s.ready }

func (s *stubResult) Get(context.Context) (string, error) {
	<-s.ready

	return "", errors.New("publish failed")
}

// A publish abandoned at the caller's deadline is still in flight, and its later
// failure pauses the key with nobody waiting for it.
func TestPubSubPublisher_resume(t *testing.T) {
	t.Parallel()

	stub := &stubPublisher{resumed: make(chan string, 1)}
	result := &stubResult{ready: make(chan struct{})}

	(&pubSubPublisher{publisher: stub}).resume(t.Context(), result, "account_1")
	test.EqOp(t, 0, len(stub.resumed))

	close(result.ready)

	select {
	case key := <-stub.resumed:
		test.EqOp(t, "account_1", key)
	case <-time.After(5 * time.Second):
		t.Fatal("the ordering key was left paused")
	}
}

// TestPubSubPublisher_Container holds the publisher subtests that need a real
// emulator container to drive Publish end to end so we can assert the data it
// observes. It boots its own container (the shared one in TestPubSub_Container
// lives in another file); runWithContainerBackedPubSub owns its lifecycle.
func TestPubSubPublisher_Container(T *testing.T) {
	T.Parallel()

	runWithContainerBackedPubSub(T, func(infra *pubsubTestInfra) {
		T.Run("observes topic and length on publish", func(t *testing.T) {
			t.Parallel()

			ctx := t.Context()
			topicName := infra.newTopic(t)

			provider := infra.newPublisherProvider(t)

			publisher, err := provider.NewPublisher(ctx, topicName)
			must.NoError(t, err)
			must.NotNil(t, publisher)

			// Seeded as buildPubSubPublisher seeds it: the topic is stated once at
			// construction, not at each Publish.
			obs := observability.NewRecordingObserverWithValues(map[string]any{keys.TopicKey: topicName})
			publisher.(*pubSubPublisher).o11y = obs

			inputData := &struct {
				Name string `json:"name"`
			}{
				Name: t.Name(),
			}

			test.NoError(t, publisher.Publish(ctx, inputData))

			op := obs.ObservedOperationWithData(t, map[string]any{
				keys.TopicKey: topicName,
			})
			op.Observed(t, observability.ObservedKeyFunc(keys.LengthKey, func(v any) bool {
				n, ok := v.(int)
				return ok && n > 0
			}))
			test.SliceEmpty(t, op.Errors)
		})

		// The client refuses a message carrying an ordering key unless the
		// publisher was built with EnableMessageOrdering, and it refuses it
		// locally, so this fails at Publish rather than at the server if the
		// provider ever stops setting it.
		T.Run("publishes with an ordering key", func(t *testing.T) {
			t.Parallel()

			ctx := t.Context()
			topicName := infra.newTopic(t)

			provider := infra.newPublisherProvider(t)

			publisher, err := provider.NewPublisher(ctx, topicName)
			must.NoError(t, err)
			must.NotNil(t, publisher)

			inputData := &struct {
				Name string `json:"name"`
			}{
				Name: t.Name(),
			}

			for range 3 {
				test.NoError(t, publisher.Publish(ctx, inputData, messagequeue.WithOrderingKey("account_123")))
			}
		})

		// A failed publish on an ordering key pauses that key inside the client:
		// every later message for it is refused until ResumePublish. Publish
		// resumes the key itself, so a transient failure does not leave the key
		// permanently dead.
		T.Run("recovers an ordering key from a failed publish", func(t *testing.T) {
			t.Parallel()

			ctx := t.Context()

			// Deliberately not created yet, so the first publish fails.
			topicName := fmt.Sprintf("projects/%s/topics/topic-%s", infra.projectID, identifiers.New())

			provider := infra.newPublisherProvider(t)

			publisher, err := provider.NewPublisher(ctx, topicName)
			must.NoError(t, err)

			inputData := map[string]string{"name": t.Name()}

			test.Error(t, publisher.Publish(ctx, inputData, messagequeue.WithOrderingKey("account_123")))

			created, err := infra.client.TopicAdminClient.CreateTopic(ctx, &pubsubpb.Topic{Name: topicName})
			must.NoError(t, err)
			must.NotNil(t, created)

			// Without the resume this is ErrPublishingPaused forever, whatever
			// the topic does.
			test.NoError(t, publisher.Publish(ctx, inputData, messagequeue.WithOrderingKey("account_123")))
		})

		T.Run("publishes with a deduplication key it ignores", func(t *testing.T) {
			t.Parallel()

			ctx := t.Context()
			topicName := infra.newTopic(t)

			provider := infra.newPublisherProvider(t)

			publisher, err := provider.NewPublisher(ctx, topicName)
			must.NoError(t, err)

			test.NoError(t, publisher.Publish(ctx, map[string]string{"name": t.Name()}, messagequeue.WithDeduplicationKey("event_456")))
		})
	})
}
