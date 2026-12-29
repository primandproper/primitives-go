package kafka

import (
	"context"
	"errors"
	"fmt"
	"sync"
	"sync/atomic"
	"testing"
	"time"

	"github.com/primandproper/primitives-go/v3/messagequeue"
	"github.com/primandproper/primitives-go/v3/messagequeue/internal/mqmetrics"
	"github.com/primandproper/primitives-go/v3/observability"
	"github.com/primandproper/primitives-go/v3/observability/keys"
	"github.com/primandproper/primitives-go/v3/observability/metrics"
	"github.com/primandproper/primitives-go/v3/observability/metrics/metricstest"
	metricsmock "github.com/primandproper/primitives-go/v3/observability/metrics/mock"
	metricsnoop "github.com/primandproper/primitives-go/v3/observability/metrics/noop"

	"github.com/segmentio/kafka-go"
	"github.com/shoenig/test"
	"github.com/shoenig/test/must"
	"go.opentelemetry.io/otel/metric"
)

// observedTopic is the topic these consumers are built against. It stands in
// for what provideKafkaConsumer seeds onto the observer.
const observedTopic = "observed-topic"

// mockKafkaReader serves queued messages and then blocks, as a reader does at the
// end of a topic.
type mockKafkaReader struct {
	commitErr error
	messages  chan kafka.Message
	fetchErrs chan error
	committed []kafka.Message
	closes    int
	mu        sync.Mutex
}

func newMockKafkaReader(messages ...kafka.Message) *mockKafkaReader {
	m := &mockKafkaReader{messages: make(chan kafka.Message, len(messages)), fetchErrs: make(chan error, 8)}
	for i := range messages {
		m.messages <- messages[i]
	}

	return m
}

func (m *mockKafkaReader) FetchMessage(ctx context.Context) (kafka.Message, error) {
	select {
	case err := <-m.fetchErrs:
		return kafka.Message{}, err
	default:
	}

	select {
	case msg := <-m.messages:
		return msg, nil
	case <-ctx.Done():
		return kafka.Message{}, ctx.Err()
	}
}

func (m *mockKafkaReader) CommitMessages(ctx context.Context, msgs ...kafka.Message) error {
	// As kafka-go's reader does.
	if err := ctx.Err(); err != nil {
		return err
	}

	m.mu.Lock()
	defer m.mu.Unlock()
	m.committed = append(m.committed, msgs...)

	return m.commitErr
}

func (m *mockKafkaReader) Close() error {
	m.mu.Lock()
	defer m.mu.Unlock()
	m.closes++

	return nil
}

// buildTestConsumer builds a consumer over reader, seeded as provideKafkaConsumer
// seeds it.
func buildTestConsumer(t *testing.T, reader kafkaReader, handler messagequeue.Handler, opts ...messagequeue.ConsumerOption) (*kafkaConsumer, *observability.RecordingObserver) {
	t.Helper()

	instruments, err := mqmetrics.NewConsumer(metricsnoop.NewMetricsProvider(), t.Name())
	must.NoError(t, err)

	o, err := messagequeue.NewConsumerOptions(opts...)
	must.NoError(t, err)

	obs := observability.NewRecordingObserverWithValues(map[string]any{keys.TopicKey: observedTopic})

	return newKafkaConsumer(obs, instruments, reader, handler, o, nil), obs
}

func Test_kafkaConsumer_Consume(T *testing.T) {
	T.Parallel()

	errHandler := errors.New("handler failed")

	T.Run("returns why its context ended, and closes the reader", func(t *testing.T) {
		t.Parallel()

		reader := newMockKafkaReader()
		c, _ := buildTestConsumer(t, reader, nil)

		ctx, cancel := context.WithTimeout(t.Context(), 20*time.Millisecond)
		defer cancel()

		test.ErrorIs(t, c.Consume(ctx), context.DeadlineExceeded)
		test.EqOp(t, 1, reader.closes)
	})

	T.Run("closing a consumer that never consumed closes the reader", func(t *testing.T) {
		t.Parallel()

		reader := newMockKafkaReader()
		c, _ := buildTestConsumer(t, reader, nil)

		must.NoError(t, c.Close(t.Context()))
		test.EqOp(t, 1, reader.closes)
		test.ErrorIs(t, c.Consume(t.Context()), messagequeue.ErrConsumerClosed)
	})

	T.Run("hands over the message and its metadata, then commits", func(t *testing.T) {
		t.Parallel()

		sent := kafka.Message{
			Topic: "orders", Partition: 3, Offset: 41,
			Key: []byte("account_1"), Value: []byte("body"),
			Headers: []kafka.Header{{Key: "kind", Value: []byte("greeting")}},
		}
		reader := newMockKafkaReader(sent)

		ctx, cancel := context.WithCancel(t.Context())

		var received messagequeue.Message

		c, obs := buildTestConsumer(t, reader, func(_ context.Context, msg messagequeue.Message) error {
			received = msg
			cancel()

			return nil
		})

		test.ErrorIs(t, c.Consume(ctx), context.Canceled)
		test.Eq(t, messagequeue.Message{
			ID:          "orders/3/41",
			Body:        []byte("body"),
			OrderingKey: "account_1",
			Attributes:  map[string]string{"kind": "greeting"},
		}, received)
		test.Eq(t, []kafka.Message{sent}, reader.committed)

		op := obs.ObservedOperationWithData(t, map[string]any{keys.TopicKey: observedTopic, keys.LengthKey: 4})
		test.True(t, op.Ended)
		test.SliceEmpty(t, op.Errors)
	})

	T.Run("a handler error stops it, and nothing later is committed", func(t *testing.T) {
		t.Parallel()

		reader := newMockKafkaReader(kafka.Message{Offset: 0}, kafka.Message{Offset: 1})

		var (
			calls    int
			reported []error
		)

		c, obs := buildTestConsumer(t, reader, func(context.Context, messagequeue.Message) error {
			calls++

			return errHandler
		}, messagequeue.WithErrorHandler(func(_ context.Context, _ messagequeue.Message, err error) {
			reported = append(reported, err)
		}))

		test.ErrorIs(t, c.Consume(t.Context()), errHandler)
		test.EqOp(t, 1, calls)
		test.SliceEmpty(t, reader.committed)
		test.EqOp(t, 1, reader.closes)
		must.SliceLen(t, 1, reported)
		test.ErrorIs(t, reported[0], errHandler)

		op := obs.ObservedOperationWithData(t, map[string]any{keys.TopicKey: observedTopic})
		test.True(t, op.Ended)
		must.SliceLen(t, 1, op.Errors)
	})

	T.Run("a message handled while Close waits is committed", func(t *testing.T) {
		t.Parallel()

		reader := newMockKafkaReader(kafka.Message{Offset: 7})
		started, returned := make(chan struct{}), make(chan error, 1)

		c, _ := buildTestConsumer(t, reader, func(ctx context.Context, _ messagequeue.Message) error {
			close(started)
			<-ctx.Done()

			return nil
		}, messagequeue.WithErrorHandler(func(_ context.Context, _ messagequeue.Message, err error) {
			t.Errorf("a handled message was reported as failed: %v", err)
		}))

		go func() { returned <- c.Consume(t.Context()) }()

		<-started
		must.NoError(t, c.Close(t.Context()))
		test.ErrorIs(t, <-returned, messagequeue.ErrConsumerClosed)
		must.SliceLen(t, 1, reader.committed)
		test.EqOp(t, int64(7), reader.committed[0].Offset)
	})

	T.Run("a commit error is reported and does not stop it", func(t *testing.T) {
		t.Parallel()

		reader := newMockKafkaReader(kafka.Message{Offset: 0}, kafka.Message{Offset: 1})
		reader.commitErr = errors.New("commit failed")

		ctx, cancel := context.WithCancel(t.Context())

		var reported []error

		c, _ := buildTestConsumer(t, reader, func(context.Context, messagequeue.Message) error { return nil },
			messagequeue.WithErrorHandler(func(_ context.Context, _ messagequeue.Message, err error) {
				if reported = append(reported, err); len(reported) == 2 {
					cancel()
				}
			}))

		test.ErrorIs(t, c.Consume(ctx), context.Canceled)
		must.SliceLen(t, 2, reported)
		test.ErrorIs(t, reported[0], reader.commitErr)
	})

	T.Run("a failed fetch is retried", func(t *testing.T) {
		t.Parallel()

		reader := newMockKafkaReader(kafka.Message{Value: []byte("after")})
		reader.fetchErrs <- errors.New("fetch failed")

		ctx, cancel := context.WithCancel(t.Context())

		c, _ := buildTestConsumer(t, reader, func(context.Context, messagequeue.Message) error {
			cancel()

			return nil
		})

		test.ErrorIs(t, c.Consume(ctx), context.Canceled)
		test.SliceLen(t, 1, reader.committed)
	})
}

func Test_kafkaConsumer_Consume_concurrently(T *testing.T) {
	T.Parallel()

	T.Run("handles partitions at once and each in order", func(t *testing.T) {
		t.Parallel()

		const partitions, perPartition = 3, 20

		var messages []kafka.Message
		for offset := range perPartition {
			for partition := range partitions {
				messages = append(messages, kafka.Message{Partition: partition, Offset: int64(offset)})
			}
		}

		reader := newMockKafkaReader(messages...)
		ctx, cancel := context.WithCancel(t.Context())

		var (
			handled atomic.Int64
			running [partitions]atomic.Int64
			barrier sync.WaitGroup
			first   [partitions]sync.Once
		)

		barrier.Add(partitions)

		c, _ := buildTestConsumer(t, reader, func(_ context.Context, msg messagequeue.Message) error {
			var partition, offset int
			if _, err := fmt.Sscanf(msg.ID, "/%d/%d", &partition, &offset); err != nil {
				return err
			}

			test.EqOp(t, int64(1), running[partition].Add(1))
			defer running[partition].Add(-1)

			// Every partition's first message waits for all the others', which
			// only ends if the partitions really are handled at once.
			first[partition].Do(func() {
				barrier.Done()
				barrier.Wait()
			})

			if handled.Add(1) == int64(len(messages)) {
				cancel()
			}

			return nil
		}, messagequeue.WithConcurrency(partitions))

		test.ErrorIs(t, c.Consume(ctx), context.Canceled)
		must.SliceLen(t, len(messages), reader.committed)

		next := map[int]int64{}
		for i := range reader.committed {
			msg := &reader.committed[i]
			test.EqOp(t, next[msg.Partition], msg.Offset)
			next[msg.Partition]++
		}
	})

	T.Run("a failure stops its own partition and lets the others finish", func(t *testing.T) {
		t.Parallel()

		errHandler := errors.New("handler failed")
		reader := newMockKafkaReader(
			kafka.Message{Partition: 0, Offset: 0}, kafka.Message{Partition: 1, Offset: 0},
			kafka.Message{Partition: 0, Offset: 1}, kafka.Message{Partition: 1, Offset: 1},
		)

		started, failed := make(chan struct{}), make(chan struct{})

		c, _ := buildTestConsumer(t, reader, func(ctx context.Context, msg messagequeue.Message) error {
			switch msg.ID {
			case "/0/0":
				<-started

				return errHandler
			case "/1/0":
				close(started)
				<-failed

				// Not canceled by its neighbor.
				return ctx.Err()
			default:
				t.Errorf("message %s was handled after the failure", msg.ID)

				return nil
			}
		}, messagequeue.WithConcurrency(2), messagequeue.WithErrorHandler(func(context.Context, messagequeue.Message, error) {
			// The failing lane stops the consumer straight after this returns.
			time.AfterFunc(100*time.Millisecond, func() { close(failed) })
		}))

		test.ErrorIs(t, c.Consume(t.Context()), errHandler)
		must.SliceLen(t, 1, reader.committed)
		test.EqOp(t, 1, reader.committed[0].Partition)
	})
}

func TestNewKafkaConsumerProvider(T *testing.T) {
	T.Parallel()

	T.Run("standard", func(t *testing.T) {
		t.Parallel()

		cfg := Config{
			Brokers: []string{"localhost:9092"},
			GroupID: "test-group",
		}

		actual := NewKafkaConsumerProvider(cfg)
		test.NotNil(t, actual)
	})
}

func Test_consumerProvider_NewConsumer(T *testing.T) {
	T.Parallel()

	T.Run("standard", func(t *testing.T) {
		t.Parallel()

		ctx := t.Context()

		cfg := Config{
			Brokers: []string{"localhost:9092"},
			GroupID: "test-group",
		}

		provider := NewKafkaConsumerProvider(cfg)
		must.NotNil(t, provider)

		hf := func(context.Context, messagequeue.Message) error { return nil }

		actual, err := provider.NewConsumer(ctx, t.Name(), hf)
		test.NoError(t, err)
		test.NotNil(t, actual)
	})

	T.Run("with empty topic", func(t *testing.T) {
		t.Parallel()

		ctx := t.Context()

		cfg := Config{
			Brokers: []string{"localhost:9092"},
			GroupID: "test-group",
		}

		provider := NewKafkaConsumerProvider(cfg)
		must.NotNil(t, provider)

		actual, err := provider.NewConsumer(ctx, "", nil)
		test.Error(t, err)
		test.ErrorIs(t, err, messagequeue.ErrEmptyTopicName)
		test.Nil(t, actual)
	})

	T.Run("with an invalid concurrency", func(t *testing.T) {
		t.Parallel()

		provider := NewKafkaConsumerProvider(Config{Brokers: []string{"localhost:9092"}, GroupID: "test-group"})

		actual, err := provider.NewConsumer(t.Context(), t.Name(), nil, messagequeue.WithConcurrency(0))
		test.ErrorIs(t, err, messagequeue.ErrInvalidConcurrency)
		test.Nil(t, actual)
	})

	T.Run("with error creating consumed counter", func(t *testing.T) {
		t.Parallel()

		ctx := t.Context()

		mp := &metricsmock.ProviderMock{
			NewInt64CounterFunc: func(_ string, _ ...metric.Int64CounterOption) (metrics.Int64Counter, error) {
				return metricstest.Int64Counter(t, "x"), errors.New("counter error")
			},
		}

		cfg := Config{
			Brokers: []string{"localhost:9092"},
			GroupID: "test-group",
		}

		provider := NewKafkaConsumerProvider(cfg, WithMetricsProvider(mp))
		must.NotNil(t, provider)

		hf := func(context.Context, messagequeue.Message) error { return nil }

		actual, err := provider.NewConsumer(ctx, t.Name(), hf)
		test.Error(t, err)
		test.Nil(t, actual)

		test.SliceLen(t, 1, mp.NewInt64CounterCalls())
	})

	T.Run("rejects a second consumer for the same topic", func(t *testing.T) {
		t.Parallel()

		ctx := t.Context()

		cfg := Config{
			Brokers: []string{"localhost:9092"},
			GroupID: "test-group",
		}

		provider := NewKafkaConsumerProvider(cfg)
		must.NotNil(t, provider)

		hf := func(context.Context, messagequeue.Message) error { return nil }

		first, err := provider.NewConsumer(ctx, t.Name(), hf)
		test.NoError(t, err)
		test.NotNil(t, first)

		// The second caller used to get the first caller's consumer, wired to the
		// first caller's handler — so their own handler never saw a message, with
		// nothing failing and nothing logged. Worse once a handler error has
		// stopped that consumer's read loop: the cached instance is permanently
		// dead and still handed out.
		second, err := provider.NewConsumer(ctx, t.Name(), hf)
		test.ErrorIs(t, err, messagequeue.ErrConsumerAlreadyRegistered)
		test.Nil(t, second)
	})
}
