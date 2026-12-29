package sqs

import (
	"context"
	"errors"
	"slices"
	"sync"
	"testing"

	"github.com/primandproper/primitives-go/v3/messagequeue"
	"github.com/primandproper/primitives-go/v3/observability"
	"github.com/primandproper/primitives-go/v3/observability/keys"
	loggingnoop "github.com/primandproper/primitives-go/v3/observability/logging/noop"
	"github.com/primandproper/primitives-go/v3/observability/metrics"
	metricsmock "github.com/primandproper/primitives-go/v3/observability/metrics/mock"
	tracingnoop "github.com/primandproper/primitives-go/v3/observability/tracing/noop"

	"github.com/aws/aws-sdk-go-v2/aws"
	"github.com/aws/aws-sdk-go-v2/service/sqs"
	"github.com/aws/aws-sdk-go-v2/service/sqs/types"
	"github.com/shoenig/test"
	"github.com/shoenig/test/must"
	"go.opentelemetry.io/otel/metric"
	metricnoop "go.opentelemetry.io/otel/metric/noop"
)

const testQueueURL = "https://sqs.us-east-1.amazonaws.com/123456789/test-queue"

// mockMessageReceiver serves batches in turn and then long-polls forever.
type mockMessageReceiver struct {
	batches  chan []types.Message
	failures chan error
	inputs   []*sqs.ReceiveMessageInput
	deleted  []string
	// changes are the visibility changes asked for, and fail is what each
	// request is answered with, by receipt handle.
	changes []visibilityChange
	fail    map[string]types.BatchResultErrorEntry
	// queueTimeout answers GetQueueAttributes, which fails while lookupErrs is
	// not empty.
	queueTimeout string
	lookupErrs   []error
	lookups      int
	mu           sync.Mutex
}

type visibilityChange struct {
	handles []string
	seconds int32
}

func newMockMessageReceiver(batches ...[]types.Message) *mockMessageReceiver {
	m := &mockMessageReceiver{batches: make(chan []types.Message, len(batches)), failures: make(chan error, 8), queueTimeout: "30"}
	for _, batch := range batches {
		m.batches <- batch
	}

	return m
}

func (m *mockMessageReceiver) ReceiveMessage(ctx context.Context, input *sqs.ReceiveMessageInput, _ ...func(*sqs.Options)) (*sqs.ReceiveMessageOutput, error) {
	m.mu.Lock()
	m.inputs = append(m.inputs, input)
	m.mu.Unlock()

	select {
	case err := <-m.failures:
		return nil, err
	default:
	}

	select {
	case batch := <-m.batches:
		return &sqs.ReceiveMessageOutput{Messages: batch}, nil
	case <-ctx.Done():
		return nil, ctx.Err()
	}
}

func (m *mockMessageReceiver) DeleteMessage(ctx context.Context, input *sqs.DeleteMessageInput, _ ...func(*sqs.Options)) (*sqs.DeleteMessageOutput, error) {
	// As the AWS client does.
	if err := ctx.Err(); err != nil {
		return nil, err
	}

	m.mu.Lock()
	defer m.mu.Unlock()
	m.deleted = append(m.deleted, aws.ToString(input.ReceiptHandle))

	return &sqs.DeleteMessageOutput{}, nil
}

func (m *mockMessageReceiver) ChangeMessageVisibilityBatch(ctx context.Context, input *sqs.ChangeMessageVisibilityBatchInput, _ ...func(*sqs.Options)) (*sqs.ChangeMessageVisibilityBatchOutput, error) {
	if err := ctx.Err(); err != nil {
		return nil, err
	}

	m.mu.Lock()
	defer m.mu.Unlock()

	output := &sqs.ChangeMessageVisibilityBatchOutput{}
	change := visibilityChange{seconds: input.Entries[0].VisibilityTimeout}

	for _, entry := range input.Entries {
		handle := aws.ToString(entry.ReceiptHandle)
		change.handles = append(change.handles, handle)

		if failure, ok := m.fail[handle]; ok {
			failure.Id = entry.Id
			output.Failed = append(output.Failed, failure)
		}
	}

	slices.Sort(change.handles)
	m.changes = append(m.changes, change)

	return output, nil
}

func (m *mockMessageReceiver) GetQueueAttributes(context.Context, *sqs.GetQueueAttributesInput, ...func(*sqs.Options)) (*sqs.GetQueueAttributesOutput, error) {
	m.mu.Lock()
	defer m.mu.Unlock()

	m.lookups++

	if len(m.lookupErrs) > 0 {
		err := m.lookupErrs[0]
		m.lookupErrs = m.lookupErrs[1:]

		return nil, err
	}

	return &sqs.GetQueueAttributesOutput{Attributes: map[string]string{
		string(types.QueueAttributeNameVisibilityTimeout): m.queueTimeout,
	}}, nil
}

// sqsMessage is a message whose body doubles as its receipt handle.
func sqsMessage(body, group string) types.Message {
	msg := types.Message{Body: aws.String(body), ReceiptHandle: aws.String(body), Attributes: map[string]string{}}
	if group != "" {
		msg.Attributes[string(types.MessageSystemAttributeNameMessageGroupId)] = group
	}

	return msg
}

func buildTestConsumer(t *testing.T, receiver messageReceiver, handler messagequeue.Handler, opts ...messagequeue.ConsumerOption) *sqsConsumer {
	t.Helper()

	return buildTestConsumerWithConfig(t, receiver, Config{}, handler, opts...)
}

func buildTestConsumerWithConfig(t *testing.T, receiver messageReceiver, cfg Config, handler messagequeue.Handler, opts ...messagequeue.ConsumerOption) *sqsConsumer {
	t.Helper()

	o, err := messagequeue.NewConsumerOptions(opts...)
	must.NoError(t, err)

	c, err := provideSQSConsumer(loggingnoop.NewLogger(), tracingnoop.NewTracerProvider(), nil, receiver, testQueueURL, cfg.WithDefaults(), handler, o, nil)
	must.NoError(t, err)

	return c
}

func Test_sqsConsumer_Consume(T *testing.T) {
	T.Parallel()

	T.Run("hands over the message and its metadata, then deletes it", func(t *testing.T) {
		t.Parallel()

		sent := sqsMessage("body", "account_1")
		sent.MessageId = aws.String("id-1")
		sent.Attributes[string(types.MessageSystemAttributeNameApproximateReceiveCount)] = "3"
		sent.MessageAttributes = map[string]types.MessageAttributeValue{
			"kind":   {DataType: aws.String("String"), StringValue: aws.String("greeting")},
			"binary": {DataType: aws.String("Binary"), BinaryValue: []byte("bytes")},
		}

		receiver := newMockMessageReceiver([]types.Message{sent})
		ctx, cancel := context.WithCancel(t.Context())

		var received messagequeue.Message

		c := buildTestConsumer(t, receiver, func(_ context.Context, msg messagequeue.Message) error {
			received = msg
			cancel()

			return nil
		})

		test.ErrorIs(t, c.Consume(ctx), context.Canceled)
		test.Eq(t, messagequeue.Message{
			ID:          "id-1",
			Body:        []byte("body"),
			OrderingKey: "account_1",
			Attempt:     3,
			Attributes:  map[string]string{"kind": "greeting", "binary": "bytes"},
		}, received)
		test.Eq(t, []string{"body"}, receiver.deleted)

		input := receiver.inputs[0]
		test.EqOp(t, testQueueURL, aws.ToString(input.QueueUrl))
		test.EqOp(t, int32(DefaultMaxMessages), input.MaxNumberOfMessages)
		test.EqOp(t, int32(longPollWaitSeconds), input.WaitTimeSeconds)
		test.Eq(t, []string{"All"}, input.MessageAttributeNames)
	})

	T.Run("a handler error is reported and leaves the message", func(t *testing.T) {
		t.Parallel()

		errHandler := errors.New("handler failed")
		receiver := newMockMessageReceiver([]types.Message{sqsMessage("bad", ""), sqsMessage("good", "")})
		ctx, cancel := context.WithCancel(t.Context())

		var reported []error

		c := buildTestConsumer(t, receiver, func(_ context.Context, msg messagequeue.Message) error {
			if string(msg.Body) == "bad" {
				return errHandler
			}

			cancel()

			return nil
		}, messagequeue.WithErrorHandler(func(_ context.Context, _ messagequeue.Message, err error) {
			reported = append(reported, err)
		}))

		test.ErrorIs(t, c.Consume(ctx), context.Canceled)
		test.Eq(t, []string{"good"}, receiver.deleted)
		must.SliceLen(t, 1, reported)
		test.ErrorIs(t, reported[0], errHandler)
	})

	T.Run("a message handled while Close waits is deleted", func(t *testing.T) {
		t.Parallel()

		receiver := newMockMessageReceiver([]types.Message{sqsMessage("body", "")})
		started, returned := make(chan struct{}), make(chan error, 1)

		c := buildTestConsumer(t, receiver, func(ctx context.Context, _ messagequeue.Message) error {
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
		test.Eq(t, []string{"body"}, receiver.deleted)
	})

	T.Run("a failed receive is retried", func(t *testing.T) {
		t.Parallel()

		receiver := newMockMessageReceiver([]types.Message{sqsMessage("after", "")})
		receiver.failures <- errors.New("expired credentials")

		ctx, cancel := context.WithCancel(t.Context())

		c := buildTestConsumer(t, receiver, func(context.Context, messagequeue.Message) error {
			cancel()

			return nil
		})

		test.ErrorIs(t, c.Consume(ctx), context.Canceled)
		test.Eq(t, []string{"after"}, receiver.deleted)
	})

	T.Run("empty batches and bodiless messages do not use up the concurrency", func(t *testing.T) {
		t.Parallel()

		receiver := newMockMessageReceiver(nil, []types.Message{{}}, []types.Message{sqsMessage("after", "")})
		ctx, cancel := context.WithCancel(t.Context())

		c := buildTestConsumer(t, receiver, func(context.Context, messagequeue.Message) error {
			cancel()

			return nil
		})

		test.ErrorIs(t, c.Consume(ctx), context.Canceled)
		test.Eq(t, []string{"after"}, receiver.deleted)
	})
}

func Test_groupLanes(T *testing.T) {
	T.Parallel()

	T.Run("keeps a message group together and everything else apart", func(t *testing.T) {
		t.Parallel()

		var bodies [][]string

		for _, lane := range groupLanes([]types.Message{
			sqsMessage("a1", "a"), sqsMessage("free1", ""), sqsMessage("b1", "b"), {},
			sqsMessage("a2", "a"), sqsMessage("free2", ""),
		}) {
			var lanes []string
			for _, msg := range lane {
				lanes = append(lanes, aws.ToString(msg.Body))
			}

			bodies = append(bodies, lanes)
		}

		test.Eq(t, [][]string{{"a1", "a2"}, {"free1"}, {"b1"}, {"free2"}}, bodies)
	})
}

func TestNewSQSConsumerProvider(T *testing.T) {
	T.Parallel()

	T.Run("standard", func(t *testing.T) {
		t.Parallel()

		ctx := t.Context()
		cfg := Config{}

		actual, err := NewSQSConsumerProvider(ctx, cfg)
		test.NoError(t, err)
		test.NotNil(t, actual)
	})

	T.Run("with an invalid config", func(t *testing.T) {
		t.Parallel()

		actual, err := NewSQSConsumerProvider(t.Context(), Config{MaxMessages: 11})
		test.Error(t, err)
		test.Nil(t, actual)
	})

	T.Run("with custom QueueAddress endpoint override", func(t *testing.T) {
		t.Parallel()

		ctx := t.Context()
		cfg := Config{QueueAddress: "http://localhost:4566"}

		actual, err := NewSQSConsumerProvider(ctx, cfg)
		test.NoError(t, err)
		test.NotNil(t, actual)
	})
}

func Test_consumerProvider_NewConsumer(T *testing.T) {
	T.Parallel()

	T.Run("standard", func(t *testing.T) {
		t.Parallel()

		ctx := t.Context()
		cfg := Config{}

		provider, err := NewSQSConsumerProvider(ctx, cfg)
		must.NoError(t, err)
		must.NotNil(t, provider)

		obs := observability.NewRecordingObserver()
		provider.o11y = obs

		topic := "https://sqs.us-east-1.amazonaws.com/123/test"
		actual, err := provider.NewConsumer(ctx, topic, nil)
		test.NoError(t, err)
		test.NotNil(t, actual)

		obs.ObservedOperationWithData(t, map[string]any{
			keys.TopicKey: topic,
		})
	})

	T.Run("rejects a second consumer for the same topic", func(t *testing.T) {
		t.Parallel()

		ctx := t.Context()
		cfg := Config{}
		topic := "https://sqs.us-east-1.amazonaws.com/123/cached-queue"

		provider, err := NewSQSConsumerProvider(ctx, cfg)
		must.NoError(t, err)
		must.NotNil(t, provider)

		actual, err := provider.NewConsumer(ctx, topic, nil)
		test.NoError(t, err)
		test.NotNil(t, actual)

		// The second caller used to get the first caller's consumer, wired to the
		// first caller's handler, and their own handler never saw a message.
		actual2, err := provider.NewConsumer(ctx, topic, nil)
		test.ErrorIs(t, err, messagequeue.ErrConsumerAlreadyRegistered)
		test.Nil(t, actual2)
	})

	T.Run("with an invalid concurrency", func(t *testing.T) {
		t.Parallel()

		provider, err := NewSQSConsumerProvider(t.Context(), Config{})
		must.NoError(t, err)

		actual, err := provider.NewConsumer(t.Context(), testQueueURL, nil, messagequeue.WithConcurrency(-1))
		test.ErrorIs(t, err, messagequeue.ErrInvalidConcurrency)
		test.Nil(t, actual)
	})

	T.Run("with empty topic returns error", func(t *testing.T) {
		t.Parallel()

		ctx := t.Context()
		cfg := Config{}

		provider, err := NewSQSConsumerProvider(ctx, cfg)
		must.NoError(t, err)
		must.NotNil(t, provider)

		obs := observability.NewRecordingObserver()
		provider.o11y = obs

		actual, err := provider.NewConsumer(ctx, "", nil)
		test.Error(t, err)
		test.Nil(t, actual)
		test.ErrorIs(t, err, messagequeue.ErrEmptyTopicName)

		// The failure itself must have been recorded on the operation.
		op := obs.ObservedOperationWithKeys(t)
		must.SliceLen(t, 1, op.Errors)
	})
}

func Test_provideSQSConsumer(T *testing.T) {
	T.Parallel()

	T.Run("returns error when NewInt64Counter fails", func(t *testing.T) {
		t.Parallel()

		mp := &metricsmock.ProviderMock{
			NewInt64CounterFunc: func(string, ...metric.Int64CounterOption) (metrics.Int64Counter, error) {
				return metricnoop.Int64Counter{}, errors.New("forced error")
			},
		}

		actual, err := provideSQSConsumer(loggingnoop.NewLogger(), tracingnoop.NewTracerProvider(), mp, nil, "t", Config{}, nil, &messagequeue.ConsumerOptions{}, nil)
		test.Error(t, err)
		test.Nil(t, actual)
		test.SliceLen(t, 1, mp.NewInt64CounterCalls())
	})
}

func Test_instrumentName(T *testing.T) {
	T.Parallel()

	cases := map[string]struct{ queueURL, expected string }{
		"derives the name from the queue, not the URL": {
			queueURL: "https://sqs.us-east-1.amazonaws.com/123456789/test-queue",
			expected: "test-queue",
		},
		"a bare name is kept": {
			queueURL: "my-queue",
			expected: "my-queue",
		},
		"dots, dashes and underscores survive": {
			queueURL: "https://sqs.us-east-1.amazonaws.com/1/orders.fifo_v2-a",
			expected: "orders.fifo_v2-a",
		},
		"characters an instrument name cannot carry are replaced": {
			queueURL: "https://sqs.us-east-1.amazonaws.com/1/queue name!",
			expected: "queue_name_",
		},
		"an empty queue URL falls back": {
			queueURL: "",
			expected: "sqs",
		},
		"a trailing slash falls back rather than yielding an empty name": {
			queueURL: "https://sqs.us-east-1.amazonaws.com/123456789/",
			expected: "sqs",
		},
	}

	for name, tc := range cases {
		T.Run(name, func(t *testing.T) {
			t.Parallel()

			test.EqOp(t, tc.expected, instrumentName(tc.queueURL))
		})
	}
}
