/*
Package messagequeue provides message queue publisher and consumer interfaces with implementations for Apache Kafka, Google Pub/Sub, Redis, and Amazon SQS.

A Publisher puts a message on a topic, with optional attributes, ordering key and
deduplication key. A Consumer hands each message to a Handler as a Message,
which carries the body and whatever the broker says about it.

# What each provider guarantees

The interfaces are the same everywhere and the guarantees behind them are not.
The difference is load-bearing: choosing a provider is choosing a row.

	          delivery       order                         when a handler fails
	kafka     at least once  per ordering key              Consume stops and returns the error;
	                                                       the message comes back to the next consumer
	pubsub    at least once  per ordering key, if the      nacked; redelivered by the subscription's
	                         subscription enables it       retry policy
	sqs       at least once  per ordering key, on a        left on the queue; back after the
	                         FIFO queue only               visibility timeout
	redis     at most once   none                          lost
	noop      never          none                          no handler is ever called

At least once means a handler has to be idempotent, because redelivery is normal
operation and not an error case. Message.ID is what to key on; see the
idempotency package. At most once means a message published while nobody is
subscribed is gone, so redis is not for work that must not be lost.

On sqs, a message that fails does not hold back the rest of its group within the
batch it was received in. An ordered handler that must not skip ahead has to
check for that itself.

What a Message carries:

	          ID                      Attributes       Attempt                      OrderingKey
	kafka     topic/partition/offset  headers          0, the broker does not say   message key
	pubsub    assigned by the server  attributes       with a dead-letter policy,   ordering key
	                                                   otherwise 0
	sqs       assigned by the server  message          approximate receive count    message group ID
	                                  attributes
	redis     generated on publish    framed with the  always 1                     empty
	                                  body

# Concurrency

Every provider calls a consumer's handler one message at a time unless it was
built with WithConcurrency, which documents what order survives a higher number.

# Failures

Three things can go wrong while consuming, and each is reported in one place.
Something about one message, a handler error or a failed acknowledgement, goes to
WithErrorHandler. A failure to receive that the consumer is retrying is logged and
counted in messagequeue.receive_errors. A consumer that cannot go on returns from
Consume with the reason.

After that it is finished. Close it, which releases the topic, and build another:

	for ctx.Err() == nil {
		consumer, err := provider.NewConsumer(ctx, "orders", handle)
		if err != nil {
			return err
		}

		reason := consumer.Consume(ctx)
		if err = consumer.Close(ctx); err != nil {
			return err
		}

		// Log reason, and wait before the next attempt.
	}

The jobs package's Pool does the rest of what a worker needs: bounded
concurrency, retry, and a dead-letter destination.
*/
package messagequeue
