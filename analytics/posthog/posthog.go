package posthog

import (
	"context"
	"errors"
	"fmt"

	"github.com/primandproper/primitives-go/v3/analytics"
	"github.com/primandproper/primitives-go/v3/circuitbreaking"
	circuitbreakingcfg "github.com/primandproper/primitives-go/v3/circuitbreaking/config"
	platformerrors "github.com/primandproper/primitives-go/v3/errors"
	"github.com/primandproper/primitives-go/v3/internal/teardown"
	"github.com/primandproper/primitives-go/v3/observability"
	"github.com/primandproper/primitives-go/v3/observability/keys"
	"github.com/primandproper/primitives-go/v3/observability/logging"
	"github.com/primandproper/primitives-go/v3/observability/metrics"

	"github.com/goccy/go-json"
	"github.com/posthog/posthog-go"
)

const (
	name = "posthog_event_reporter"
)

var (
	// ErrEmptyAPIToken indicates an empty API token was provided.
	ErrEmptyAPIToken = platformerrors.New("empty Posthog API token")
	// ErrInvalidFlushInterval is returned for a WithFlushInterval that is zero
	// or negative.
	ErrInvalidFlushInterval = platformerrors.New("PostHog flush interval must be positive")
	// ErrInvalidBatchSize is returned for a WithBatchSize that is zero or
	// negative.
	ErrInvalidBatchSize = platformerrors.New("PostHog batch size must be positive")
)

var _ analytics.EventReporter = (*EventReporter)(nil)

type (
	// EventReporter is the PostHog analytics.EventReporter implementation. It is
	// exported, and returned by NewEventReporter, so a caller who has chosen
	// PostHog can depend on that choice rather than on the interface every
	// reporter shares.
	EventReporter struct {
		o11y           observability.Observer
		client         posthog.Client
		eventCounter   metrics.Int64Counter
		errorCounter   metrics.Int64Counter
		circuitBreaker circuitbreaking.CircuitBreaker
		closing        teardown.Once
	}
)

// NewEventReporter returns a new PostHog-backed EventReporter.
func NewEventReporter(apiKey string, circuitBreaker circuitbreaking.CircuitBreaker, opts ...Option) (*EventReporter, error) {
	if apiKey == "" {
		return nil, ErrEmptyAPIToken
	}

	o := newOptions(opts)
	if err := o.validate(); err != nil {
		return nil, err
	}

	mp := metrics.EnsureMetricsProvider(o.metricsProvider)

	eventCounter, err := mp.NewInt64Counter(fmt.Sprintf("%s_events", name))
	if err != nil {
		return nil, platformerrors.Wrap(err, "creating event counter")
	}

	errorCounter, err := mp.NewInt64Counter(fmt.Sprintf("%s_errors", name))
	if err != nil {
		return nil, platformerrors.Wrap(err, "creating error counter")
	}

	logger := logging.EnsureLogger(o.logger)
	circuitBreaker = circuitbreakingcfg.EnsureCircuitBreaker(circuitBreaker, circuitbreakingcfg.WithLogger(logger))

	// Drive the breaker from delivery outcomes, because Enqueue only buffers.
	// No option reaches the callback, so nothing can disconnect the breaker.
	phc := o.sdkConfig(&breakerCallback{
		circuitBreaker: circuitBreaker,
		errorCounter:   errorCounter,
		logger:         logger,
	})
	if o.sdkConfigObserver != nil {
		o.sdkConfigObserver(phc)
	}

	client, err := posthog.NewWithConfig(apiKey, phc)
	if err != nil {
		return nil, err
	}

	c := &EventReporter{
		o11y:           observability.NewObserver(name, logger, o.tracerProvider),
		client:         client,
		eventCounter:   eventCounter,
		errorCounter:   errorCounter,
		circuitBreaker: circuitBreaker,
	}

	return c, nil
}

// validate refuses a delivery setting the SDK would misread: it takes zero for
// "use the default" and rejects a negative value, and neither is what a caller
// who named one meant.
func (o *options) validate() error {
	if o.flushInterval != nil && *o.flushInterval <= 0 {
		return platformerrors.Wrapf(ErrInvalidFlushInterval, "got %s", *o.flushInterval)
	}

	if o.batchSize != nil && *o.batchSize <= 0 {
		return platformerrors.Wrapf(ErrInvalidBatchSize, "got %d", *o.batchSize)
	}

	return nil
}

// sdkConfig translates the options into the SDK's config. A setting left unset
// stays at its zero value, which the SDK replaces with its own default: for the
// endpoint, PostHog US Cloud.
func (o *options) sdkConfig(callback posthog.Callback) posthog.Config {
	phc := posthog.Config{
		Endpoint: o.endpoint,
		Callback: callback,
	}

	if o.flushInterval != nil {
		phc.Interval = *o.flushInterval
	}

	if o.batchSize != nil {
		phc.BatchSize = *o.batchSize
	}

	return phc
}

// breakerCallback bridges the PostHog client's asynchronous delivery outcomes to
// the circuit breaker. Enqueue only buffers the event, so the breaker must be
// driven from the background flush's Success/Failure callbacks to reflect real
// delivery health.
type breakerCallback struct {
	circuitBreaker circuitbreaking.CircuitBreaker
	errorCounter   metrics.Int64Counter
	logger         logging.Logger
}

func (cb *breakerCallback) Success(posthog.APIMessage) {
	if cb.circuitBreaker != nil {
		cb.circuitBreaker.Succeeded()
	}
}

// messageIdentity describes a message well enough to say which one was lost,
// without emitting its properties — those are the caller's data, and a delivery
// failure is not a reason to copy them into this service's logs.
func messageIdentity(msg posthog.APIMessage) map[string]any {
	values := map[string]any{"message.kind": fmt.Sprintf("%T", msg)}

	switch m := msg.(type) {
	case posthog.Capture:
		values["message.event"] = m.Event
		values["message.uuid"] = m.Uuid
	case posthog.Identify:
		values["message.uuid"] = m.Uuid
	case posthog.Alias:
		values["message.uuid"] = m.Uuid
	}

	return values
}

// isUnsendable accepts, for circuitbreaking.Report, the errors the SDK gives for a
// message it dropped without sending: one that will not serialize, or is too big.
// The SDK serializes with goccy/go-json, whose error types are not encoding/json's.
//
// ErrTooManyRequests is not among them. The SDK gives it when earlier batches
// are still in flight, which is what a slow PostHog looks like from here.
func isUnsendable(err error) bool {
	if errors.Is(err, posthog.ErrMessageTooBig) {
		return true
	}
	if _, ok := errors.AsType[*json.UnsupportedTypeError](err); ok {
		return true
	}
	if _, ok := errors.AsType[*json.UnsupportedValueError](err); ok {
		return true
	}
	if _, ok := errors.AsType[*json.SyntaxError](err); ok {
		return true
	}
	_, ok := errors.AsType[*json.MarshalerError](err)
	return ok
}

// Failure records a delivery the background flush could not complete.
//
// The message is named rather than discarded. This is the only notification a
// caller ever gets that an event did not arrive — Enqueue returned successfully
// long ago — so a log line saying that something failed, without saying what,
// left no way to tell which events are missing from the destination.
func (cb *breakerCallback) Failure(msg posthog.APIMessage, err error) {
	cb.errorCounter.Add(context.Background(), 1)
	if cb.circuitBreaker != nil {
		circuitbreaking.Report(cb.circuitBreaker, err, isUnsendable)
	}
	cb.logger.WithValues(messageIdentity(msg)).Error("posthog event delivery failed", err)
}

// Close is Shutdown under the name this reporter had for it first.
func (c *EventReporter) Close(ctx context.Context) error {
	return c.Shutdown(ctx)
}

// Shutdown flushes the client's buffer and closes the client. It returns when
// that finishes or when ctx is done, whichever is first; an error matching ctx's
// means the flush was still running, and buffered events may not arrive.
//
// Calling it again waits for the same flush and reports the same result.
func (c *EventReporter) Shutdown(ctx context.Context) error {
	ctx, op := c.o11y.Begin(ctx)
	defer op.End()

	// The error is returned rather than only logged: this is the final flush of
	// whatever is still buffered, and a caller shutting down is the last chance
	// anyone has to notice those events did not make it.
	if err := c.closing.Do(ctx, c.client.Close); err != nil {
		return observability.PrepareError(err, op.Span(), "closing connection")
	}

	return nil
}

// AddUser upsert's a user's identity.
func (c *EventReporter) AddUser(ctx context.Context, userID string, properties map[string]any) error {
	ctx, op := c.o11y.Begin(ctx,
		observability.WithValue(keys.UserIDKey, userID),
		observability.WithValue(keys.LengthKey, len(properties)),
	)
	defer op.End()

	if c.circuitBreaker.CannotProceed() {
		return circuitbreaking.ErrCircuitBroken
	}

	props := posthog.NewProperties()
	for k, v := range properties {
		props.Set(k, v)
	}

	err := c.client.Enqueue(posthog.Identify{
		DistinctId: userID,
		Properties: props,
	})
	if err != nil {
		c.errorCounter.Add(ctx, 1)
		c.circuitBreaker.Succeeded() // hands the call back: Enqueue only validates and buffers
		return op.Error(err, "enqueueing identify event")
	}

	c.eventCounter.Add(ctx, 1)
	// Delivery success is signaled asynchronously via the client callback, not by a
	// successful enqueue (which only buffers the event).
	return nil
}

// EventOccurred associates events with a user.
func (c *EventReporter) EventOccurred(ctx context.Context, event, userID string, properties map[string]any) error {
	ctx, op := c.o11y.Begin(ctx,
		observability.WithValue(keys.UserIDKey, userID),
		observability.WithValue("event", event),
		observability.WithValue(keys.LengthKey, len(properties)),
	)
	defer op.End()

	if c.circuitBreaker.CannotProceed() {
		return circuitbreaking.ErrCircuitBroken
	}

	props := posthog.NewProperties()
	for k, v := range properties {
		props.Set(k, v)
	}

	err := c.client.Enqueue(posthog.Capture{
		DistinctId: userID,
		Event:      event,
		Properties: props,
	})
	if err != nil {
		c.errorCounter.Add(ctx, 1)
		c.circuitBreaker.Succeeded() // hands the call back: Enqueue only validates and buffers
		return op.Error(err, "enqueueing capture event")
	}

	c.eventCounter.Add(ctx, 1)
	// Delivery success is signaled asynchronously via the client callback, not by a
	// successful enqueue (which only buffers the event).
	return nil
}

// EventOccurredAnonymous records an event for an anonymous user.
func (c *EventReporter) EventOccurredAnonymous(ctx context.Context, event, anonymousID string, properties map[string]any) error {
	ctx, op := c.o11y.Begin(ctx,
		observability.WithValue("anonymous_id", anonymousID),
		observability.WithValue("event", event),
		observability.WithValue(keys.LengthKey, len(properties)),
	)
	defer op.End()

	if c.circuitBreaker.CannotProceed() {
		return circuitbreaking.ErrCircuitBroken
	}

	props := posthog.NewProperties()
	for k, v := range properties {
		props.Set(k, v)
	}

	err := c.client.Enqueue(posthog.Capture{
		DistinctId: anonymousID,
		Event:      event,
		Properties: props,
	})
	if err != nil {
		c.errorCounter.Add(ctx, 1)
		c.circuitBreaker.Succeeded() // hands the call back: Enqueue only validates and buffers
		return op.Error(err, "enqueueing capture event")
	}

	c.eventCounter.Add(ctx, 1)
	// Delivery success is signaled asynchronously via the client callback, not by a
	// successful enqueue (which only buffers the event).
	return nil
}
