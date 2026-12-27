// Package mqtest is the contract every messagequeue provider keeps, run against
// a real broker. A provider's container tests describe the broker in a Backend
// and call Run; what is peculiar to one provider stays in its own tests.
package mqtest

import (
	"context"
	"encoding/json"
	"errors"
	"fmt"
	"sync/atomic"
	"testing"
	"time"

	"github.com/primandproper/primitives-go/v3/messagequeue"
	"github.com/primandproper/primitives-go/v3/observability/tracing"

	"github.com/shoenig/test"
	"github.com/shoenig/test/must"
	"go.opentelemetry.io/otel"
	"go.opentelemetry.io/otel/propagation"
	sdktrace "go.opentelemetry.io/otel/sdk/trace"
	"go.opentelemetry.io/otel/sdk/trace/tracetest"
	"go.opentelemetry.io/otel/trace"
)

// waitFor bounds every wait on the broker. It is only reached on failure.
const waitFor = 30 * time.Second

// keys are ordering keys that land on different partitions of an eight-partition
// Kafka topic, and so may be handled at the same time by every provider.
var keys = []string{"account_1", "account_2"}

// Backend is one provider and the broker behind it.
type Backend struct {
	// Publishers and Consumers build providers that trace to tp, and close them
	// when t ends.
	Publishers func(t *testing.T, tp tracing.Provider) messagequeue.PublisherProvider
	Consumers  func(t *testing.T, tp tracing.Provider) messagequeue.ConsumerProvider
	// NewTopic provisions a topic nothing else uses, that supports ordering keys
	// and, on Kafka, has eight partitions.
	NewTopic func(t *testing.T) string

	// FirstAttempt is Message.Attempt on a first delivery.
	FirstAttempt int
	// OrderingKeys says that the broker carries them.
	OrderingKeys bool
	// Redelivers says that a message whose handler failed comes back.
	Redelivers bool
	// StopsOnError says that a handler error ends Consume.
	StopsOnError bool
}

// installPropagator sets the propagator a service would through
// observability.InstallGlobals. Setting it again to the same thing is harmless.
func installPropagator() {
	otel.SetTextMapPropagator(propagation.TraceContext{})
}

// consumption is a consumer whose Consume is running.
type consumption struct {
	consumer messagequeue.Consumer
	returned chan error
}

func consume(t *testing.T, provider messagequeue.ConsumerProvider, topic string, handler messagequeue.Handler, opts ...messagequeue.ConsumerOption) *consumption {
	t.Helper()

	consumer, err := provider.NewConsumer(t.Context(), topic, handler, opts...)
	must.NoError(t, err)

	c := &consumption{consumer: consumer, returned: make(chan error, 1)}
	go func() { c.returned <- consumer.Consume(t.Context()) }()

	t.Cleanup(func() { c.close(t) })

	return c
}

func (c *consumption) close(t *testing.T) {
	t.Helper()

	ctx, cancel := context.WithTimeout(context.Background(), waitFor)
	defer cancel()

	must.NoError(t, c.consumer.Close(ctx))
}

func recv[T any](t *testing.T, ch <-chan T, what string) T {
	t.Helper()

	select {
	case v := <-ch:
		return v
	case <-time.After(waitFor):
		must.Unreachable(t, must.Sprintf("timed out waiting for %s", what))

		var zero T

		return zero
	}
}

func forward(received chan<- messagequeue.Message) messagequeue.Handler {
	return func(_ context.Context, msg messagequeue.Message) error {
		received <- msg

		return nil
	}
}

func newPublisher(t *testing.T, provider messagequeue.PublisherProvider, topic string) messagequeue.Publisher {
	t.Helper()

	publisher, err := provider.NewPublisher(t.Context(), topic)
	must.NoError(t, err)

	return publisher
}

// Run checks that b keeps the messagequeue contract.
func Run(t *testing.T, b *Backend) {
	t.Helper()

	installPropagator()

	for name, check := range map[string]func(*testing.T, *Backend){
		"delivers a message with its metadata":           deliversMetadata,
		"sends bytes as they are and the rest as JSON":   sendsBytes,
		"parents the handler's span to the publish":      propagatesTrace,
		"closing a consumer releases its topic":          releasesTopic,
		"stopping a publisher releases its topic":        releasesPublisher,
		"handles one message at a time by default":       isSerial,
		"handles messages concurrently when asked":       isConcurrent,
		"reports a handler error, and delivers it again": reportsErrors,
	} {
		t.Run(name, func(t *testing.T) {
			t.Parallel()
			check(t, b)
		})
	}
}

func deliversMetadata(t *testing.T, b *Backend) {
	t.Helper()

	topic := b.NewTopic(t)
	received := make(chan messagequeue.Message, 2)
	consume(t, b.Consumers(t, nil), topic, forward(received))

	publisher := newPublisher(t, b.Publishers(t, nil), topic)
	for i := range 2 {
		must.NoError(t, publisher.Publish(t.Context(), fmt.Appendf(nil, "body %d", i),
			messagequeue.WithOrderingKey(keys[0]),
			messagequeue.WithAttributes(map[string]string{"kind": "greeting", "note": "naïve\nvalue"}),
		))
	}

	first, second := recv(t, received, "the first message"), recv(t, received, "the second message")

	test.EqOp(t, "body 0", string(first.Body))
	test.EqOp(t, "greeting", first.Attributes["kind"])
	test.EqOp(t, "naïve\nvalue", first.Attributes["note"])
	test.EqOp(t, b.FirstAttempt, first.Attempt)
	test.NotEqOp(t, "", first.ID)
	test.NotEqOp(t, first.ID, second.ID)

	if b.OrderingKeys {
		test.EqOp(t, keys[0], first.OrderingKey)
	}
}

func sendsBytes(t *testing.T, b *Backend) {
	t.Helper()

	topic := b.NewTopic(t)
	received := make(chan messagequeue.Message, 3)
	consume(t, b.Consumers(t, nil), topic, forward(received))

	publisher := newPublisher(t, b.Publishers(t, nil), topic)

	for _, tc := range []*struct {
		data     any
		expected string
	}{
		{data: []byte("raw"), expected: "raw"},
		{data: json.RawMessage(`{"already": "encoded"}`), expected: `{"already": "encoded"}`},
		{data: map[string]string{"name": "x"}, expected: `{"name":"x"}`},
	} {
		must.NoError(t, publisher.Publish(t.Context(), tc.data, messagequeue.WithOrderingKey(keys[0])))
		test.EqOp(t, tc.expected, string(recv(t, received, tc.expected).Body))
	}
}

func propagatesTrace(t *testing.T, b *Backend) {
	t.Helper()

	recorder := tracetest.NewSpanRecorder()
	tp := sdktrace.NewTracerProvider(sdktrace.WithSpanProcessor(recorder))
	topic := b.NewTopic(t)

	handled := make(chan trace.SpanContext, 1)
	c := consume(t, b.Consumers(t, tp), topic, func(ctx context.Context, _ messagequeue.Message) error {
		handled <- trace.SpanContextFromContext(ctx)

		return nil
	})

	publisher := newPublisher(t, b.Publishers(t, tp), topic)

	ctx, root := tp.Tracer("test").Start(t.Context(), "caller")
	must.NoError(t, publisher.Publish(ctx, []byte("traced"), messagequeue.WithOrderingKey(keys[0])))
	root.End()

	inHandler := recv(t, handled, "the traced message")
	c.close(t)

	spans := map[trace.SpanID]sdktrace.ReadOnlySpan{}
	for _, span := range recorder.Ended() {
		spans[span.SpanContext().SpanID()] = span
	}

	// handler's span -> Publish's span -> the span started around Publish.
	consumed, ok := spans[inHandler.SpanID()]
	must.True(t, ok)
	test.EqOp(t, "consume_message", consumed.Name())
	test.True(t, consumed.Parent().IsRemote())

	published, ok := spans[consumed.Parent().SpanID()]
	must.True(t, ok)
	test.EqOp(t, root.SpanContext().SpanID(), published.Parent().SpanID())
	test.EqOp(t, root.SpanContext().TraceID(), inHandler.TraceID())
}

func releasesTopic(t *testing.T, b *Backend) {
	t.Helper()

	topic := b.NewTopic(t)
	consumers := b.Consumers(t, nil)
	publisher := newPublisher(t, b.Publishers(t, nil), topic)

	first := make(chan messagequeue.Message, 8)
	c := consume(t, consumers, topic, forward(first))

	must.NoError(t, publisher.Publish(t.Context(), []byte("before"), messagequeue.WithOrderingKey(keys[0])))
	recv(t, first, "a message on the first consumer")

	_, err := consumers.NewConsumer(t.Context(), topic, forward(first))
	test.ErrorIs(t, err, messagequeue.ErrConsumerAlreadyRegistered)

	c.close(t)
	test.ErrorIs(t, recv(t, c.returned, "Consume returning"), messagequeue.ErrConsumerClosed)
	test.ErrorIs(t, c.consumer.Consume(t.Context()), messagequeue.ErrConsumerClosed)

	second := make(chan messagequeue.Message, 8)
	replacement := consume(t, consumers, topic, forward(second))

	// Closing the first again must not take out its replacement.
	c.close(t)
	_, err = consumers.NewConsumer(t.Context(), topic, forward(first))
	test.ErrorIs(t, err, messagequeue.ErrConsumerAlreadyRegistered)

	must.NoError(t, publisher.Publish(t.Context(), []byte("after"), messagequeue.WithOrderingKey(keys[0])))

	// Closing may have interrupted the first message's acknowledgement, in which
	// case at-least-once delivery hands it to the replacement as well.
	for string(recv(t, second, "a message on the replacement").Body) != "after" { //nolint:revive // the receive is the work
	}

	replacement.close(t)
}

func releasesPublisher(t *testing.T, b *Backend) {
	t.Helper()

	topic := b.NewTopic(t)
	received := make(chan messagequeue.Message, 1)
	consume(t, b.Consumers(t, nil), topic, forward(received))

	publishers := b.Publishers(t, nil)
	first := newPublisher(t, publishers, topic)
	must.True(t, first == newPublisher(t, publishers, topic))

	first.Stop()

	second := newPublisher(t, publishers, topic)
	test.False(t, first == second)

	must.NoError(t, second.Publish(t.Context(), []byte("after"), messagequeue.WithOrderingKey(keys[0])))
	test.EqOp(t, "after", string(recv(t, received, "a message from the second publisher").Body))
}

func isSerial(t *testing.T, b *Backend) {
	t.Helper()

	const messages = 6

	topic := b.NewTopic(t)
	handled := make(chan struct{}, messages)

	var running, overlaps atomic.Int64

	consume(t, b.Consumers(t, nil), topic, func(context.Context, messagequeue.Message) error {
		if running.Add(1) > 1 {
			overlaps.Add(1)
		}

		time.Sleep(20 * time.Millisecond)
		running.Add(-1)
		handled <- struct{}{}

		return nil
	})

	publisher := newPublisher(t, b.Publishers(t, nil), topic)
	for i := range messages {
		must.NoError(t, publisher.Publish(t.Context(), map[string]int{"n": i}, messagequeue.WithOrderingKey(keys[i%len(keys)])))
	}

	for range messages {
		recv(t, handled, "a handled message")
	}

	test.EqOp(t, int64(0), overlaps.Load())
}

func isConcurrent(t *testing.T, b *Backend) {
	t.Helper()

	topic := b.NewTopic(t)
	arrived := make(chan struct{}, len(keys))
	release := make(chan struct{})

	consume(t, b.Consumers(t, nil), topic, func(context.Context, messagequeue.Message) error {
		arrived <- struct{}{}
		<-release

		return nil
	}, messagequeue.WithConcurrency(len(keys)))

	// Runs before the consumer is closed, even if the wait below fails.
	t.Cleanup(func() { close(release) })

	publisher := newPublisher(t, b.Publishers(t, nil), topic)
	for _, key := range keys {
		must.NoError(t, publisher.Publish(t.Context(), []byte(key), messagequeue.WithOrderingKey(key)))
	}

	// Neither handler returns until both have been called.
	for range keys {
		recv(t, arrived, "a handler that overlaps another")
	}
}

func reportsErrors(t *testing.T, b *Backend) {
	t.Helper()

	type report struct {
		err error
		msg messagequeue.Message
	}

	errHandler := errors.New("handler failed")
	topic := b.NewTopic(t)
	consumers := b.Consumers(t, nil)
	reported := make(chan report, 8)
	received := make(chan messagequeue.Message, 8)

	var failed atomic.Bool

	c := consume(t, consumers, topic, func(_ context.Context, msg messagequeue.Message) error {
		if !failed.Swap(true) {
			return errHandler
		}

		received <- msg

		return nil
	}, messagequeue.WithErrorHandler(func(_ context.Context, msg messagequeue.Message, err error) {
		reported <- report{msg: msg, err: err}
	}))

	publisher := newPublisher(t, b.Publishers(t, nil), topic)
	must.NoError(t, publisher.Publish(t.Context(), []byte("poison"), messagequeue.WithOrderingKey(keys[0])))

	told := recv(t, reported, "the handler error")
	test.ErrorIs(t, told.err, errHandler)
	test.EqOp(t, "poison", string(told.msg.Body))

	if b.StopsOnError {
		test.ErrorIs(t, recv(t, c.returned, "Consume returning"), errHandler)
		c.close(t)
		consume(t, consumers, topic, forward(received))
	}

	if !b.Redelivers {
		return
	}

	again := recv(t, received, "the redelivery")
	test.EqOp(t, told.msg.ID, again.ID)

	if b.FirstAttempt > 0 {
		test.EqOp(t, b.FirstAttempt+1, again.Attempt)
	}
}
