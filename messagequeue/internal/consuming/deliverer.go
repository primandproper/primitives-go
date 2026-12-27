package consuming

import (
	"context"
	"time"

	"github.com/primandproper/primitives-go/v3/messagequeue"
	"github.com/primandproper/primitives-go/v3/messagequeue/internal/mqmetrics"
	"github.com/primandproper/primitives-go/v3/observability"
	"github.com/primandproper/primitives-go/v3/observability/keys"
	"github.com/primandproper/primitives-go/v3/panicking"

	"go.opentelemetry.io/otel"
	"go.opentelemetry.io/otel/propagation"
	"go.opentelemetry.io/otel/trace"
)

// Span attributes naming a delivery.
const (
	messageIDKey       = "message_id"
	deliveryAttemptKey = "delivery_attempt"
)

// settleGrace is how long settling a message may go on once the consumer has been
// told to stop.
const settleGrace = 5 * time.Second

// Deliverer hands messages to a consumer's handler, with the span, the metrics
// and the error reporting that go around it.
type Deliverer struct {
	O11y         observability.Observer
	Instruments  *mqmetrics.Consumer
	Handler      messagequeue.Handler
	ErrorHandler messagequeue.ErrorHandler
}

// Deliver runs the handler on one message and then settle, which tells the
// broker the outcome: it is given the handler's error and returns its own
// failure. A handler that panics has failed. Either error is reported, and the
// handler's is returned.
//
// settle's context outlives ctx by settleGrace. Stopping a consumer cancels ctx
// and then waits for the handler, so on ctx itself a message handled during
// shutdown could never be acknowledged, and would be delivered again.
func (d *Deliverer) Deliver(ctx context.Context, msg messagequeue.Message, settle func(ctx context.Context, handlerErr error) error) error {
	ctx, opts := extract(ctx, msg.Attributes)

	ctx, op := d.O11y.BeginCustom(ctx, "consume_message", opts...)
	defer op.End()

	op.Set(keys.LengthKey, len(msg.Body))

	if msg.ID != "" {
		op.SpanOnly(messageIDKey, msg.ID)
	}

	if msg.Attempt > 0 {
		op.SpanOnly(deliveryAttemptKey, msg.Attempt)
	}

	startedAt := time.Now()
	handlerErr := panicking.Contain(func() error { return d.Handler(ctx, msg) })
	d.Instruments.Handled(ctx, startedAt, handlerErr)

	if handlerErr != nil {
		op.Acknowledge(handlerErr, "handling message")
	}

	settleCtx, settled := settleContext(ctx)
	settleErr := settle(settleCtx, handlerErr)

	settled()

	if settleErr != nil {
		op.Acknowledge(settleErr, "settling message")
	}

	d.report(ctx, op, msg, handlerErr)
	d.report(ctx, op, msg, settleErr)

	return handlerErr
}

// settleContext returns a context that ends settleGrace after ctx does, or that
// long from now if ctx is already done. While ctx is live it sets no limit. The
// caller must call the returned function.
func settleContext(ctx context.Context) (context.Context, context.CancelFunc) {
	settleCtx, cancel := context.WithCancel(context.WithoutCancel(ctx))

	stop := context.AfterFunc(ctx, func() {
		grace := time.NewTimer(settleGrace)
		defer grace.Stop()

		select {
		case <-grace.C:
			cancel()
		case <-settleCtx.Done():
		}
	})

	return settleCtx, func() {
		stop()
		cancel()
	}
}

// report tells the error handler about err, if there are both. A panic in it is
// contained: it runs on a goroutine whose unwinding would end the process.
func (d *Deliverer) report(ctx context.Context, op observability.Operation, msg messagequeue.Message, err error) {
	if err == nil || d.ErrorHandler == nil {
		return
	}

	if panicErr := panicking.Contain(func() error {
		d.ErrorHandler(ctx, msg, err)

		return nil
	}); panicErr != nil {
		op.Acknowledge(panicErr, "reporting message failure")
	}
}

// extract makes the publishing span the parent of the one about to start. If ctx
// already carried a span, which is the one Consume was called under or the one a
// broker's client started for the delivery, the new span links to it instead.
func extract(ctx context.Context, attributes map[string]string) (context.Context, []trace.SpanStartOption) {
	local := trace.SpanContextFromContext(ctx)

	ctx = otel.GetTextMapPropagator().Extract(ctx, propagation.MapCarrier(attributes))

	if !local.IsValid() || trace.SpanContextFromContext(ctx).Equal(local) {
		return ctx, nil
	}

	return ctx, []trace.SpanStartOption{trace.WithLinks(trace.Link{SpanContext: local})}
}
