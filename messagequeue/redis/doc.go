/*
Package redis is a messagequeue publisher and consumer over Redis pub/sub.

This is pub/sub, not Redis Streams, and the difference is the whole of what
choosing it commits a caller to.

# At-most-once, with no way to notice

Nothing is persisted. A message published while no consumer is subscribed is
gone — Redis does not buffer for a subscriber that has not arrived yet, and
there is no backlog to read on connect. A handler that returns an error does not
see the message again; the error is reported to messagequeue.WithErrorHandler and
the loop moves to the next message. There is no acknowledgement, no redelivery,
and no dead-letter path, because pub/sub has none to expose.

Work that must not be lost belongs on kafka, pubsub, or sqs, all three of which
are at-least-once. What redis is for is fanout where a missed message is
tolerable and a broker nobody has to operate is worth more than the guarantee:
cache invalidation, presence, live counters.

The one loss this package does close is the subscription race. NewConsumer
blocks for a round trip until Redis confirms the SUBSCRIBE has been registered
server-side, so a publisher racing a starting consumer cannot slip a message
into the window between "we asked to subscribe" and "the server agreed".

# Fanout, not work distribution

Every subscriber on a channel receives every message. Two replicas of a service
consuming the same topic both run the handler for each message, which is the
opposite of what a consumer group does. There is no partitioning and no
ordering guarantee beyond what a single Redis connection happens to deliver.

This is why the publisher ignores messagequeue.WithOrderingKey and
messagequeue.WithDeduplicationKey. There is nothing here for an ordering key to name — no partitions, no
groups, no per-key sequencing — and nothing that deduplicates, so a key given to
this publisher changes nothing. It is accepted rather than rejected so that a
caller can pass the same options to whichever publisher it was wired with, but a
caller who needs ordering needs kafka, pubsub or sqs, not a different call.

# The wire format

A Redis message is one string with nothing beside it. To carry an ID, attributes
and trace context as the other providers do, the publisher puts a line in front of
the body:

	primitives-go/messagequeue/1 {"attributes":{"kind":"greeting"},"id":"d0s..."}
	the body, byte for byte

The consumer takes it off again, so a Handler sees exactly the body that was
published. A message without that line, from redis-cli or another client, is
delivered whole, with no ID and no attributes. The other direction does not work
by itself: anything else that subscribes to a channel this package publishes to
has to skip the first line, and that includes this package's own consumer from
before it wrote one. Deploy the consumers of a topic before its publishers.

# Lifecycle

Both providers validate their config at construction and build the client there,
so an address list Redis cannot use is a startup error rather than a nil client
that panics on first publish. A publisher's Stop releases its topic and nothing
else — the client is shared across every topic, and the provider's Close is what
releases it. A consumer is subscribed from the moment it is built, and closes its
subscription when Consume returns or the consumer is closed.

One consumer per topic per provider: a second NewConsumer for the same topic
returns messagequeue.ErrConsumerAlreadyRegistered until the first is closed, rather
than handing back the first caller's consumer wired to the first caller's handler.

# TLS and clusters

The connection is plaintext by default. Set cfg.TLS.Enabled to encrypt it, with
cfg.TLS.CAFile when the server's certificate is not from a public CA; see
config.ClientTLS.

A cluster is inferred from more than one address, and one reached through a
single address is declared with cfg.Cluster. cfg.DB selects a database other than
0, but pub/sub ignores the database: a message published in one reaches the
subscribers in all of them.
*/
package redis
