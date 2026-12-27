package messagequeue

import (
	"context"

	platformerrors "github.com/primandproper/primitives-go/v3/errors"
)

// DefaultConcurrency is how many messages a consumer handles at once unless
// WithConcurrency says otherwise: one, on every provider.
const DefaultConcurrency = 1

type (
	// Message is one consumed message and what the broker says about it.
	Message struct {
		// Attributes are the headers the message was published with: what the
		// publisher gave WithAttributes, plus whatever the propagator added to
		// carry trace context. Nil or empty when there are none.
		Attributes map[string]string

		// ID identifies the message to its broker, and is the same on every
		// redelivery, so it is what an idempotent handler keys on.
		//
		// It identifies one publish, not one event: a publisher that retries
		// after a timeout may put the same body on the queue twice, under two
		// IDs. sqs and pubsub assign it. kafka has no message ID, so it is
		// "topic/partition/offset". On redis the publisher generates it, and it
		// is empty for a message some other client published.
		ID string

		// OrderingKey is the key the message was published with, on the brokers
		// that carry one. It is always empty on redis.
		OrderingKey string

		// Body is the payload, exactly as published.
		Body []byte

		// Attempt counts deliveries of this message, 1 being the first, and is
		// 0 where the broker does not say. kafka never does, and pubsub does
		// only for a subscription with a dead-letter policy. sqs calls its count
		// approximate. redis never redelivers, so there it is always 1.
		Attempt int
	}

	// Handler handles one consumed message. What a returned error causes differs
	// by provider; see the package documentation.
	Handler func(ctx context.Context, msg Message) error

	// ErrorHandler is told about each message that was not handled and
	// acknowledged: err is what the Handler returned, or why the broker could
	// not be told the message was done.
	//
	// It is a report, not a decision. It runs on the consumer's goroutine after
	// the outcome is settled, so a slow one holds up the messages behind it, and
	// above a concurrency of one it is called concurrently.
	ErrorHandler func(ctx context.Context, msg Message, err error)

	// Consumer reads messages off a queue and hands each to its Handler.
	//
	// A consumer is single-use. Once Consume has returned, for whatever reason,
	// Close it and ask the provider for another. The package documentation has
	// what each provider guarantees about delivery and order.
	Consumer interface {
		// Consume blocks until ctx is done or the consumer cannot continue, and
		// returns why; it never returns nil. The error is ctx's own when ctx
		// ended it, and ErrConsumerClosed when Close did.
		//
		// Handler errors are not returned. They go to WithErrorHandler, and to
		// the consumer's logs and metrics regardless. The one that does stop a
		// consumer is kafka's, where it is therefore also the reason returned.
		// Failures to receive are retried with backoff where the broker's client
		// treats them as transient, and are logged and counted meanwhile.
		//
		// It returns only once every Handler call it made has returned. A second
		// call returns ErrConsumerAlreadyStarted.
		Consume(ctx context.Context) error

		// Close stops Consume as canceling its context would, waits for it to
		// return, and releases the topic, so that the provider can build another
		// consumer for it. A message whose Handler succeeds meanwhile is still
		// acknowledged. It works on a consumer that never consumed, and more than
		// once.
		//
		// If ctx is done first Close returns its error, and the topic stays
		// registered, because a handler is still running. Call it again to
		// finish. A Handler must not close its own consumer: Close would be
		// waiting for the Handler.
		Close(ctx context.Context) error
	}

	// ConsumerProvider is a function that provides a Consumer for a given topic.
	//
	// One consumer per topic: a second NewConsumer for a topic that already has
	// one returns ErrConsumerAlreadyRegistered rather than silently handing back
	// the first caller's consumer, wired to the first caller's handler. Closing
	// the first makes room for the second.
	ConsumerProvider interface {
		Close()
		NewConsumer(ctx context.Context, topic string, handler Handler, opts ...ConsumerOption) (Consumer, error)
	}

	// ConsumerOptions is the resolved form of the options given to NewConsumer.
	// Callers set it through the With functions; ConsumerProvider
	// implementations read it, after resolving their variadic through
	// NewConsumerOptions.
	ConsumerOptions struct {
		// ErrorHandler is told about each message that failed. Nil means nobody
		// is, beyond the consumer's own logs and metrics.
		ErrorHandler ErrorHandler
		// Concurrency is how many Handler calls may be running at once.
		Concurrency int
	}

	// ConsumerOption configures a single consumer.
	ConsumerOption func(*ConsumerOptions)
)

var (
	// ErrConsumerAlreadyRegistered is returned when a second consumer is
	// requested for a topic a provider already has one for.
	//
	// Providers cache consumers by topic, and the cache used to win silently:
	// the second caller got the first caller's consumer, wired to the first
	// caller's handler, and their own handler was never invoked for any message.
	// Nothing failed and nothing logged — the messages simply went somewhere else.
	//
	// One consumer per topic per provider is the rule; a caller that wants two
	// behaviors for one topic multiplexes inside its own handler, and one that is
	// replacing a consumer closes it first.
	ErrConsumerAlreadyRegistered = platformerrors.New("a consumer is already registered for this topic")

	// ErrConsumerClosed is returned by Consume when Close ended it, or had
	// already been called.
	ErrConsumerClosed = platformerrors.New("consumer is closed")

	// ErrConsumerAlreadyStarted is returned by a second call to Consume, whether
	// or not the first has returned.
	ErrConsumerAlreadyStarted = platformerrors.New("consumer has already been started")

	// ErrInvalidConcurrency is returned when WithConcurrency was given a number
	// below one.
	ErrInvalidConcurrency = platformerrors.New("consumer concurrency must be at least 1")
)

// NewConsumerOptions resolves a NewConsumer call's variadic into the options
// every ConsumerProvider implementation reads. Options apply in order, so the
// last one to set a field wins, and a nil option is skipped.
//
// It is exported for the same reason NewPublishOptions is: implementations live
// outside this package, and the default and its validation belong in one place.
func NewConsumerOptions(opts ...ConsumerOption) (*ConsumerOptions, error) {
	o := &ConsumerOptions{Concurrency: DefaultConcurrency}

	for _, opt := range opts {
		if opt != nil {
			opt(o)
		}
	}

	if o.Concurrency < 1 {
		return nil, platformerrors.Wrapf(ErrInvalidConcurrency, "got %d", o.Concurrency)
	}

	return o, nil
}

// WithErrorHandler sets what is told about each message that failed.
func WithErrorHandler(fn ErrorHandler) ConsumerOption {
	return func(o *ConsumerOptions) { o.ErrorHandler = fn }
}

// WithConcurrency sets how many Handler calls a consumer may have running at
// once. The default is one, on every provider.
//
// Order survives a higher number only where there is a key to preserve it by:
//
//   - kafka never runs two messages of one partition at once, because its
//     commits are cumulative. The number of partitions the consumer is assigned
//     is therefore the most concurrency it can have.
//   - sqs never runs two messages of one message group at once, on a FIFO queue.
//   - pubsub never runs two messages of one ordering key at once, on a
//     subscription with message ordering enabled.
//   - redis has no key, and loses what order it had.
func WithConcurrency(n int) ConsumerOption {
	return func(o *ConsumerOptions) { o.Concurrency = n }
}
