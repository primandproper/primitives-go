package messagequeue

import (
	"context"

	platformerrors "github.com/primandproper/primitives-go/v3/errors"
)

type (
	// Publisher writes messages onto a queue.
	//
	// # Per-message options
	//
	// Both methods take PublishOptions, which carry what the message is rather
	// than how the publisher is built — its ordering key, its deduplication key
	// and its attributes. They are per call because one publisher serves every
	// entity on its topic, and all three belong to the entity.
	//
	// An option a backend has no concept for is ignored rather than rejected, so
	// that a caller can pass the same options to whichever publisher it was
	// wired with. PublishOptions documents, field by field, which backends
	// honor what.
	//
	// # What goes on the wire
	//
	// A []byte or json.RawMessage is sent as it is. Anything else is encoded as
	// JSON. A caller with another codec encodes first and publishes the bytes.
	//
	// # Trace context
	//
	// Every publish injects its span's context into the message's attributes,
	// through the globally configured OpenTelemetry propagator, and every
	// consumer extracts it, so a handler's span descends from the publish that
	// caused it. A process that has configured no propagator injects nothing;
	// observability.InstallGlobals configures one.
	Publisher interface {
		// Stop halts all publishing and releases the topic: the provider's next
		// NewPublisher for it builds a new publisher rather than returning this
		// one. A provider hands every caller for a topic the same publisher, so
		// stopping it stops it for all of them.
		Stop()
		// Publish writes a message onto a message queue. It gives up when ctx is
		// done, in which case the message may or may not have been sent.
		Publish(ctx context.Context, data any, opts ...PublishOption) error
		// PublishAsync writes a message onto a message queue, logging any error
		// instead of returning it.
		//
		// "Async" names the error handling, not the delivery: it publishes on the
		// calling goroutine and returns when the publish has finished, exactly as
		// Publish does. A caller that wants the publish off its own goroutine has
		// to arrange that itself.
		PublishAsync(ctx context.Context, data any, opts ...PublishOption)
	}

	// PublisherProvider is a function that provides a Publisher for a given topic.
	PublisherProvider interface {
		Close()
		Ping(ctx context.Context) error
		NewPublisher(ctx context.Context, topic string) (Publisher, error)
	}
)

var (
	// ErrEmptyTopicName is returned when a topic name is empty.
	ErrEmptyTopicName = platformerrors.New("empty topic name")
)
