package redis

import (
	"context"
	"errors"
	"sync/atomic"
	"testing"

	"github.com/primandproper/primitives-go/v3/messagequeue"
	"github.com/primandproper/primitives-go/v3/messagequeue/internal/mqmetrics"
	"github.com/primandproper/primitives-go/v3/observability"
	"github.com/primandproper/primitives-go/v3/observability/keys"
	loggingnoop "github.com/primandproper/primitives-go/v3/observability/logging/noop"
	"github.com/primandproper/primitives-go/v3/observability/metrics"
	metricsmock "github.com/primandproper/primitives-go/v3/observability/metrics/mock"
	tracingnoop "github.com/primandproper/primitives-go/v3/observability/tracing/noop"

	"github.com/redis/go-redis/v9"
	"github.com/shoenig/test"
	"github.com/shoenig/test/must"
	"go.opentelemetry.io/otel/metric"
	metricnoop "go.opentelemetry.io/otel/metric/noop"
)

// fakeSubscription is a subscription whose messages a test supplies.
type fakeSubscription struct {
	messages chan *redis.Message
	closes   atomic.Int64
}

func (f *fakeSubscription) Channel(...redis.ChannelOption) <-chan *redis.Message { return f.messages }

func (f *fakeSubscription) Close() error {
	f.closes.Add(1)

	return nil
}

func newFakeSubscription(payloads ...string) *fakeSubscription {
	f := &fakeSubscription{messages: make(chan *redis.Message, len(payloads))}
	for _, payload := range payloads {
		f.messages <- &redis.Message{Payload: payload}
	}

	return f
}

func buildTestConsumer(t *testing.T, subscription channelProvider, handler messagequeue.Handler, opts ...messagequeue.ConsumerOption) (*redisConsumer, *observability.RecordingObserver) {
	t.Helper()

	instruments, err := mqmetrics.NewConsumer(nil, t.Name())
	must.NoError(t, err)

	o, err := messagequeue.NewConsumerOptions(opts...)
	must.NoError(t, err)

	obs := observability.NewRecordingObserverWithValues(map[string]any{keys.TopicKey: t.Name()})

	return newRedisConsumer(obs, instruments, subscription, handler, o, nil), obs
}

func Test_redisConsumer_Consume(T *testing.T) {
	T.Parallel()

	T.Run("carries on after a handler error", func(t *testing.T) {
		t.Parallel()

		errHandler := errors.New("handler failed")
		subscription := newFakeSubscription("bad", "good")
		ctx, cancel := context.WithCancel(t.Context())

		var reported []error

		c, obs := buildTestConsumer(t, subscription, func(_ context.Context, msg messagequeue.Message) error {
			if string(msg.Body) == "bad" {
				return errHandler
			}

			cancel()

			return nil
		}, messagequeue.WithErrorHandler(func(_ context.Context, _ messagequeue.Message, err error) {
			reported = append(reported, err)
		}))

		test.ErrorIs(t, c.Consume(ctx), context.Canceled)
		test.EqOp(t, int64(1), subscription.closes.Load())
		must.SliceLen(t, 1, reported)
		test.ErrorIs(t, reported[0], errHandler)

		op := obs.ObservedOperationWithData(t, map[string]any{keys.TopicKey: t.Name(), keys.LengthKey: len("bad")})
		must.SliceLen(t, 1, op.Errors)
	})

	T.Run("says so when the subscription goes away", func(t *testing.T) {
		t.Parallel()

		subscription := newFakeSubscription()
		close(subscription.messages)

		c, _ := buildTestConsumer(t, subscription, nil)
		test.ErrorContains(t, c.Consume(t.Context()), "subscription was closed")
	})
}

func Test_consumerProvider_NewConsumer(T *testing.T) {
	T.Parallel()

	T.Run("standard", func(t *testing.T) {
		t.Parallel()

		ctx := t.Context()

		cfg, containerShutdown, err := BuildContainerBackedRedisConfigForTest(t)
		if err != nil {
			t.Skipf("Skipping test due to container setup failure: %v", err)
		}
		defer func() {
			if containerShutdown != nil {
				test.NoError(t, containerShutdown(ctx))
			}
		}()

		conPro, err := NewRedisConsumerProvider(t.Context(), *cfg)
		must.NoError(t, err)
		must.NotNil(t, conPro)

		hf := func(context.Context, messagequeue.Message) error { return nil }
		actual, err := conPro.NewConsumer(ctx, t.Name(), hf)
		test.NoError(t, err)
		test.NotNil(t, actual)
	})

	T.Run("rejects a second consumer for the same topic", func(t *testing.T) {
		t.Parallel()

		ctx := t.Context()

		cfg, containerShutdown, err := BuildContainerBackedRedisConfigForTest(t)
		if err != nil {
			t.Skipf("Skipping test due to container setup failure: %v", err)
		}
		defer func() {
			if containerShutdown != nil {
				test.NoError(t, containerShutdown(ctx))
			}
		}()

		conPro, err := NewRedisConsumerProvider(t.Context(), *cfg)
		must.NoError(t, err)
		must.NotNil(t, conPro)

		hf := func(context.Context, messagequeue.Message) error { return nil }

		first, err := conPro.NewConsumer(ctx, t.Name(), hf)
		test.NoError(t, err)
		must.NotNil(t, first)

		// The second caller used to get the first caller's consumer, wired to the
		// first caller's handler — so their own handler never saw a message, with
		// nothing failing and nothing logged.
		second, err := conPro.NewConsumer(ctx, t.Name(), hf)
		test.ErrorIs(t, err, messagequeue.ErrConsumerAlreadyRegistered)
		test.Nil(t, second)
	})

	T.Run("with empty topic", func(t *testing.T) {
		t.Parallel()

		cfg := Config{
			QueueAddresses: []string{t.Name()},
		}

		conPro, err := NewRedisConsumerProvider(t.Context(), cfg)
		must.NoError(t, err)
		must.NotNil(t, conPro)

		actual, err := conPro.NewConsumer(t.Context(), "", nil)
		test.Nil(t, actual)
		test.ErrorIs(t, err, messagequeue.ErrEmptyTopicName)
	})
}

func Test_provideRedisConsumer(T *testing.T) {
	T.Parallel()

	T.Run("returns error when NewInt64Counter fails", func(t *testing.T) {
		t.Parallel()

		mp := &metricsmock.ProviderMock{
			NewInt64CounterFunc: func(string, ...metric.Int64CounterOption) (metrics.Int64Counter, error) {
				return metricnoop.Int64Counter{}, errors.New("forced error")
			},
		}

		actual, err := provideRedisConsumer(t.Context(), loggingnoop.NewLogger(), tracingnoop.NewTracerProvider(), mp, nil, "t", nil, &messagequeue.ConsumerOptions{}, nil)
		test.Error(t, err)
		test.Nil(t, actual)
		test.SliceLen(t, 1, mp.NewInt64CounterCalls())
	})
}
