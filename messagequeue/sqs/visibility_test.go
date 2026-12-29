package sqs

import (
	"context"
	"errors"
	"testing"
	"testing/synctest"
	"time"

	"github.com/primandproper/primitives-go/v3/config"
	"github.com/primandproper/primitives-go/v3/messagequeue"

	"github.com/aws/aws-sdk-go-v2/aws"
	"github.com/aws/aws-sdk-go-v2/service/sqs/types"
	"github.com/shoenig/test"
	"github.com/shoenig/test/must"
)

// consumeFor runs c for d and then closes it.
func consumeFor(t *testing.T, c *sqsConsumer, d time.Duration) {
	t.Helper()

	returned := make(chan error, 1)
	go func() { returned <- c.Consume(t.Context()) }()

	time.Sleep(d)
	must.NoError(t, c.Close(t.Context()))
	test.ErrorIs(t, <-returned, messagequeue.ErrConsumerClosed)
}

// handlerTaking is a handler that ignores its context.
func handlerTaking(d time.Duration) messagequeue.Handler {
	return func(context.Context, messagequeue.Message) error {
		time.Sleep(d)

		return nil
	}
}

func Test_sqsConsumer_visibility(T *testing.T) {
	T.Parallel()

	T.Run("receives with the configured batch size and timeout", func(t *testing.T) {
		t.Parallel()

		synctest.Test(t, func(t *testing.T) {
			receiver := newMockMessageReceiver()
			cfg := Config{MaxMessages: 3, VisibilityTimeout: config.Duration(time.Minute)}

			consumeFor(t, buildTestConsumerWithConfig(t, receiver, cfg, handlerTaking(0)), time.Second)

			must.SliceLen(t, 1, receiver.inputs)
			test.EqOp(t, 3, receiver.inputs[0].MaxNumberOfMessages)
			test.EqOp(t, 60, receiver.inputs[0].VisibilityTimeout)
			test.EqOp(t, 0, receiver.lookups)
			test.SliceEmpty(t, receiver.changes)
		})
	})

	T.Run("extends every message it holds, waiting ones included, until its handler returns", func(t *testing.T) {
		t.Parallel()

		synctest.Test(t, func(t *testing.T) {
			// No body, no handler, and so nothing to hold it for.
			bodiless := types.Message{ReceiptHandle: aws.String("bodiless")}
			receiver := newMockMessageReceiver([]types.Message{sqsMessage("a", ""), bodiless, sqsMessage("b", "")})
			cfg := Config{VisibilityTimeout: config.Duration(10 * time.Second)}

			// a is handled until 12s and b until 24s; the beats are 5s apart.
			consumeFor(t, buildTestConsumerWithConfig(t, receiver, cfg, handlerTaking(12*time.Second)), time.Minute)

			test.Eq(t, []visibilityChange{
				{handles: []string{"a", "b"}, seconds: 10},
				{handles: []string{"a", "b"}, seconds: 10},
				{handles: []string{"b"}, seconds: 10},
				{handles: []string{"b"}, seconds: 10},
			}, receiver.changes)
			test.Eq(t, []string{"a", "b"}, receiver.deleted)
		})
	})

	T.Run("a message whose handler failed is neither extended nor given back", func(t *testing.T) {
		t.Parallel()

		synctest.Test(t, func(t *testing.T) {
			receiver := newMockMessageReceiver([]types.Message{sqsMessage("a", "")})

			consumeFor(t, buildTestConsumer(t, receiver, func(context.Context, messagequeue.Message) error {
				return errors.New("handler failed")
			}), time.Hour)

			test.SliceEmpty(t, receiver.changes)
			test.SliceEmpty(t, receiver.deleted)
		})
	})

	T.Run("uses the queue's own timeout when none is configured", func(t *testing.T) {
		t.Parallel()

		synctest.Test(t, func(t *testing.T) {
			receiver := newMockMessageReceiver([]types.Message{sqsMessage("a", "")}, []types.Message{sqsMessage("b", "")})
			receiver.queueTimeout = "40"

			consumeFor(t, buildTestConsumer(t, receiver, handlerTaking(15*time.Second)), time.Minute)

			test.EqOp(t, 0, receiver.inputs[0].VisibilityTimeout)
			test.EqOp(t, 1, receiver.lookups)
			test.Eq(t, []visibilityChange{{handles: []string{"b"}, seconds: 40}}, receiver.changes)
		})
	})

	T.Run("goes on without a heartbeat while the queue's timeout cannot be read", func(t *testing.T) {
		t.Parallel()

		synctest.Test(t, func(t *testing.T) {
			receiver := newMockMessageReceiver(
				[]types.Message{sqsMessage("a", "")}, []types.Message{sqsMessage("b", "")}, []types.Message{sqsMessage("c", "")},
			)
			receiver.lookupErrs = []error{errors.New("access denied")}

			// The retry is a minute later: after b, and before c.
			consumeFor(t, buildTestConsumer(t, receiver, handlerTaking(40*time.Second)), 3*time.Minute)

			test.EqOp(t, 2, receiver.lookups)
			test.Eq(t, []string{"a", "b", "c"}, receiver.deleted)
			test.Eq(t, []visibilityChange{
				{handles: []string{"c"}, seconds: 30},
				{handles: []string{"c"}, seconds: 30},
			}, receiver.changes)
		})
	})

	T.Run("a queue that hides nothing gets no heartbeat", func(t *testing.T) {
		t.Parallel()

		synctest.Test(t, func(t *testing.T) {
			receiver := newMockMessageReceiver([]types.Message{sqsMessage("a", "")})
			receiver.queueTimeout = "0"

			consumeFor(t, buildTestConsumer(t, receiver, handlerTaking(time.Minute)), time.Hour)

			test.SliceEmpty(t, receiver.changes)
		})
	})

	T.Run("the heartbeat can be turned off", func(t *testing.T) {
		t.Parallel()

		synctest.Test(t, func(t *testing.T) {
			receiver := newMockMessageReceiver([]types.Message{sqsMessage("a", "")})

			consumeFor(t, buildTestConsumerWithConfig(t, receiver, Config{DisableHeartbeat: true}, handlerTaking(time.Minute)), time.Hour)

			test.EqOp(t, 0, receiver.lookups)
			test.SliceEmpty(t, receiver.changes)
		})
	})

	T.Run("stops extending a message SQS refuses to extend, but not one that failed in passing", func(t *testing.T) {
		t.Parallel()

		synctest.Test(t, func(t *testing.T) {
			receiver := newMockMessageReceiver([]types.Message{sqsMessage("a", ""), sqsMessage("b", "")})
			receiver.fail = map[string]types.BatchResultErrorEntry{
				"a": {SenderFault: true, Code: aws.String("ReceiptHandleIsInvalid")},
				"b": {Code: aws.String("InternalError")},
			}

			consumeFor(t, buildTestConsumer(t, receiver, handlerTaking(20*time.Second)), time.Minute)

			test.Eq(t, []visibilityChange{
				{handles: []string{"a", "b"}, seconds: 30},
				{handles: []string{"b"}, seconds: 30},
			}, receiver.changes)
		})
	})

	T.Run("stopping calls no more handlers and gives back the rest", func(t *testing.T) {
		t.Parallel()

		synctest.Test(t, func(t *testing.T) {
			// One message group, and so one lane, for half of them.
			receiver := newMockMessageReceiver([]types.Message{
				sqsMessage("0", "g"), sqsMessage("1", "g"), sqsMessage("2", "g"), sqsMessage("3", "g"), sqsMessage("4", "g"),
				sqsMessage("5", ""), sqsMessage("6", ""), sqsMessage("7", ""), sqsMessage("8", ""), sqsMessage("9", ""),
			})
			ctx, cancel := context.WithCancel(t.Context())
			calls := 0

			// The second handler outlives the context by more than half the
			// timeout, so it needs the heartbeat after the consumer was stopped.
			c := buildTestConsumer(t, receiver, func(context.Context, messagequeue.Message) error {
				calls++
				if calls == 2 {
					cancel()
					time.Sleep(20 * time.Second)
				}

				return nil
			})

			test.ErrorIs(t, c.Consume(ctx), context.Canceled)
			test.EqOp(t, 2, calls)
			test.Eq(t, []string{"0", "1"}, receiver.deleted)
			test.Eq(t, []visibilityChange{
				{handles: []string{"1", "2", "3", "4", "5", "6", "7", "8", "9"}, seconds: 30},
				{handles: []string{"2", "3", "4", "5", "6", "7", "8", "9"}, seconds: 0},
			}, receiver.changes)
		})
	})
}

func Test_heldMessages_changeVisibility(T *testing.T) {
	T.Parallel()

	T.Run("sends no more than ten at a time", func(t *testing.T) {
		t.Parallel()

		receiver := newMockMessageReceiver()
		c := buildTestConsumer(t, receiver, nil)

		for range 23 {
			msg := sqsMessage("m", "")
			c.held.add(&msg)
		}

		c.held.changeVisibility(t.Context(), time.Second)

		sizes := make([]int, 0, len(receiver.changes))
		for _, change := range receiver.changes {
			sizes = append(sizes, len(change.handles))
		}

		test.Eq(t, []int{10, 10, 3}, sizes)
	})
}
