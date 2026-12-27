package consuming_test

import (
	"context"
	"errors"
	"testing"
	"testing/synctest"
	"time"

	"github.com/primandproper/primitives-go/v3/messagequeue"
	"github.com/primandproper/primitives-go/v3/messagequeue/internal/consuming"
	"github.com/primandproper/primitives-go/v3/messagequeue/internal/mqmetrics"
	"github.com/primandproper/primitives-go/v3/messagequeue/internal/publishing"
	"github.com/primandproper/primitives-go/v3/observability"
	"github.com/primandproper/primitives-go/v3/observability/keys"
	"github.com/primandproper/primitives-go/v3/panicking"

	"github.com/shoenig/test"
	"github.com/shoenig/test/must"
	"go.opentelemetry.io/otel"
	"go.opentelemetry.io/otel/propagation"
	sdktrace "go.opentelemetry.io/otel/sdk/trace"
	"go.opentelemetry.io/otel/sdk/trace/tracetest"
)

var errLoop = errors.New("broker refused")

func untilDone(ctx context.Context) error {
	<-ctx.Done()

	return ctx.Err()
}

func TestLifecycle(T *testing.T) {
	T.Parallel()

	T.Run("returns the loop's reason, and releases without evicting", func(t *testing.T) {
		t.Parallel()

		var released, evicted int

		l := consuming.NewLifecycle(func() { released++ }, func() { evicted++ })

		test.ErrorIs(t, l.Run(t.Context(), func(context.Context) error { return errLoop }), errLoop)
		test.EqOp(t, 1, released)
		test.EqOp(t, 0, evicted)

		test.ErrorIs(t, l.Run(t.Context(), untilDone), messagequeue.ErrConsumerAlreadyStarted)

		// A consumer that has stopped closes under a context that is done.
		ctx, cancel := context.WithCancel(t.Context())
		cancel()

		must.NoError(t, l.Close(ctx))
		must.NoError(t, l.Close(ctx))
		test.EqOp(t, 1, released)
		test.EqOp(t, 1, evicted)
	})

	T.Run("never returns nil", func(t *testing.T) {
		t.Parallel()

		l := consuming.NewLifecycle(nil, nil)
		test.Error(t, l.Run(t.Context(), func(context.Context) error { return nil }))
	})

	T.Run("prefers its context's reason", func(t *testing.T) {
		t.Parallel()

		ctx, cancel := context.WithCancel(t.Context())
		l := consuming.NewLifecycle(nil, nil)

		test.ErrorIs(t, l.Run(ctx, func(context.Context) error {
			cancel()

			return errLoop
		}), context.Canceled)
	})

	T.Run("Close before Run releases, evicts and refuses", func(t *testing.T) {
		t.Parallel()

		var released, evicted int

		l := consuming.NewLifecycle(func() { released++ }, func() { evicted++ })
		must.NoError(t, l.Close(t.Context()))
		test.EqOp(t, 1, released)
		test.EqOp(t, 1, evicted)
		test.ErrorIs(t, l.Run(t.Context(), untilDone), messagequeue.ErrConsumerClosed)
	})

	T.Run("keeps the topic while a handler outlasts Close", func(t *testing.T) {
		t.Parallel()

		started, finish, returned := make(chan struct{}), make(chan struct{}), make(chan error, 1)
		evicted := 0
		l := consuming.NewLifecycle(nil, func() { evicted++ })

		go func() {
			returned <- l.Run(t.Context(), func(context.Context) error {
				close(started)
				<-finish

				return nil
			})
		}()

		<-started

		ctx, cancel := context.WithTimeout(t.Context(), 10*time.Millisecond)
		defer cancel()

		test.ErrorIs(t, l.Close(ctx), context.DeadlineExceeded)
		test.EqOp(t, 0, evicted)

		close(finish)
		must.NoError(t, l.Close(t.Context()))
		test.EqOp(t, 1, evicted)
		test.ErrorIs(t, <-returned, messagequeue.ErrConsumerClosed)
	})
}

func TestLimiter(T *testing.T) {
	T.Parallel()

	T.Run("holds back until a slot frees", func(t *testing.T) {
		t.Parallel()

		l := consuming.NewLimiter(1)
		finish := make(chan struct{})

		must.NoError(t, l.Acquire(t.Context()))
		l.Go(func() { <-finish })

		ctx, cancel := context.WithTimeout(t.Context(), 10*time.Millisecond)
		defer cancel()

		test.ErrorIs(t, l.Acquire(ctx), context.DeadlineExceeded)

		close(finish)
		l.Wait()
		must.NoError(t, l.Acquire(t.Context()))
		l.Release()

		// A free slot does not outvote a context that is done.
		for range 50 {
			test.Error(t, l.Acquire(ctx))
		}
	})
}

func newDeliverer(t *testing.T, o11y observability.Observer, handler messagequeue.Handler, onError messagequeue.ErrorHandler) *consuming.Deliverer {
	t.Helper()

	instruments, err := mqmetrics.NewConsumer(nil, t.Name())
	must.NoError(t, err)

	return &consuming.Deliverer{O11y: o11y, Instruments: instruments, Handler: handler, ErrorHandler: onError}
}

func TestDeliverer_Deliver(T *testing.T) {
	T.Parallel()

	T.Run("a panic is a failure the broker and the error handler hear about", func(t *testing.T) {
		t.Parallel()

		var settled, reported error

		obs := observability.NewRecordingObserver()
		d := newDeliverer(t, obs,
			func(context.Context, messagequeue.Message) error { panic("boom") },
			func(_ context.Context, _ messagequeue.Message, err error) {
				reported = err

				panic("and again")
			})

		err := d.Deliver(t.Context(), messagequeue.Message{ID: "1", Attempt: 2, Body: []byte("xyz")}, func(_ context.Context, handlerErr error) error {
			settled = handlerErr

			return nil
		})

		_, ok := errors.AsType[*panicking.PanicError](err)
		test.True(t, ok)
		test.ErrorIs(t, settled, err)
		test.ErrorIs(t, reported, err)

		op := obs.ObservedOperationWithData(t, map[string]any{keys.LengthKey: 3, "message_id": "1", "delivery_attempt": 2})
		test.True(t, op.Ended)
	})

	T.Run("a failure to settle is reported and not returned", func(t *testing.T) {
		t.Parallel()

		errSettle := errors.New("commit failed")

		var reported error

		d := newDeliverer(t, observability.NewRecordingObserver(),
			func(context.Context, messagequeue.Message) error { return nil },
			func(_ context.Context, _ messagequeue.Message, err error) { reported = err })

		test.NoError(t, d.Deliver(t.Context(), messagequeue.Message{}, func(context.Context, error) error { return errSettle }))
		test.ErrorIs(t, reported, errSettle)
	})

	T.Run("settling outlives a stopped consumer, but not forever", func(t *testing.T) {
		t.Parallel()

		synctest.Test(t, func(t *testing.T) {
			ctx, cancel := context.WithCancel(t.Context())

			var reported error

			d := newDeliverer(t, observability.NewRecordingObserver(),
				func(context.Context, messagequeue.Message) error { return nil },
				func(_ context.Context, _ messagequeue.Message, err error) { reported = err })

			var stoppedAt time.Time

			must.NoError(t, d.Deliver(ctx, messagequeue.Message{}, func(ctx context.Context, _ error) error {
				// No limit while the consumer is running.
				time.Sleep(time.Hour)
				must.NoError(t, ctx.Err())

				cancel()

				stoppedAt = time.Now()

				synctest.Wait()
				must.NoError(t, ctx.Err())

				<-ctx.Done()

				return ctx.Err()
			}))

			test.EqOp(t, 5*time.Second, time.Since(stoppedAt))
			test.ErrorIs(t, reported, context.Canceled)
		})
	})

	T.Run("descends from the publisher's span and links to the local one", func(t *testing.T) {
		t.Parallel()

		otel.SetTextMapPropagator(propagation.TraceContext{})

		recorder := tracetest.NewSpanRecorder()
		tp := sdktrace.NewTracerProvider(sdktrace.WithSpanProcessor(recorder))

		publishCtx, publish := tp.Tracer("t").Start(t.Context(), "publish")
		consumeCtx, local := tp.Tracer("t").Start(t.Context(), "local")

		d := newDeliverer(t, observability.NewObserver("t", nil, tp),
			func(context.Context, messagequeue.Message) error { return nil }, nil)
		settle := func(context.Context, error) error { return nil }

		must.NoError(t, d.Deliver(consumeCtx, messagequeue.Message{Attributes: publishing.Attributes(publishCtx, nil)}, settle))
		must.NoError(t, d.Deliver(consumeCtx, messagequeue.Message{}, settle))

		spans := recorder.Ended()
		must.SliceLen(t, 2, spans)

		test.EqOp(t, publish.SpanContext().SpanID(), spans[0].Parent().SpanID())
		must.SliceLen(t, 1, spans[0].Links())
		test.EqOp(t, local.SpanContext().SpanID(), spans[0].Links()[0].SpanContext.SpanID())

		// With nothing to extract, the local span stays the parent.
		test.EqOp(t, local.SpanContext().SpanID(), spans[1].Parent().SpanID())
		test.SliceEmpty(t, spans[1].Links())
	})
}
