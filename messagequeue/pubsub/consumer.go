package pubsub

import (
	"context"
	"fmt"
	"strings"
	"sync"
	"time"

	"github.com/primandproper/primitives-go/v3/errors"
	"github.com/primandproper/primitives-go/v3/internal/teardown"
	"github.com/primandproper/primitives-go/v3/messagequeue"
	"github.com/primandproper/primitives-go/v3/messagequeue/internal/consuming"
	"github.com/primandproper/primitives-go/v3/messagequeue/internal/mqmetrics"
	"github.com/primandproper/primitives-go/v3/messagequeue/internal/topics"
	"github.com/primandproper/primitives-go/v3/observability"
	"github.com/primandproper/primitives-go/v3/observability/keys"
	"github.com/primandproper/primitives-go/v3/observability/logging"
	"github.com/primandproper/primitives-go/v3/observability/metrics"
	"github.com/primandproper/primitives-go/v3/observability/tracing"

	"cloud.google.com/go/pubsub/v2"
)

type (
	pubSubConsumer struct {
		o11y         observability.Observer
		instruments  *mqmetrics.Consumer
		deliverer    *consuming.Deliverer
		lifecycle    *consuming.Lifecycle
		client       *pubsub.Client
		subscription string
		concurrency  int
	}
)

var _ messagequeue.Consumer = (*pubSubConsumer)(nil)

// shutdownGrace is how long a stopping consumer waits, once its handlers have
// returned, for the client to send what it still has to.
const shutdownGrace = 5 * time.Second

// buildPubSubConsumer provides a Pub/Sub-backed pubSubConsumer.
func buildPubSubConsumer(
	logger logging.Logger,
	tracerProvider tracing.Provider,
	metricsProvider metrics.Provider,
	pubsubClient *pubsub.Client,
	topic, subscription string,
	handler messagequeue.Handler,
	opts *messagequeue.ConsumerOptions,
	evict func(),
) (*pubSubConsumer, error) {
	instruments, err := mqmetrics.NewConsumer(metricsProvider, topic)
	if err != nil {
		return nil, err
	}

	o11y := observability.NewObserverWithValues(fmt.Sprintf("%s_consumer", topic), logger, tracerProvider, map[string]any{keys.TopicKey: topic})

	return &pubSubConsumer{
		subscription: subscription,
		o11y:         o11y,
		client:       pubsubClient,
		instruments:  instruments,
		concurrency:  opts.Concurrency,
		deliverer: &consuming.Deliverer{
			O11y:         o11y,
			Instruments:  instruments,
			Handler:      handler,
			ErrorHandler: opts.ErrorHandler,
		},
		lifecycle: consuming.NewLifecycle(nil, evict),
	}, nil
}

// subscriptionNameForTopic resolves the subscription resource name for a topic.
// A fully qualified topic (projects/{project}/topics/{id}) maps to the sibling
// subscription; a short name is qualified with projectID, mirroring how the
// publisher qualifies short topic names.
func subscriptionNameForTopic(projectID, topic string) string {
	if strings.HasPrefix(topic, "projects/") {
		return strings.Replace(topic, "/topics/", "/subscriptions/", 1)
	}
	return fmt.Sprintf("projects/%s/subscriptions/%s", projectID, topic)
}

// Consume receives from the subscription until ctx is done or Pub/Sub reports an
// error its client will not retry, such as a subscription that does not exist.
func (c *pubSubConsumer) Consume(ctx context.Context) error {
	return c.lifecycle.Run(ctx, c.consume)
}

// Close stops the consumer and releases the topic.
func (c *pubSubConsumer) Close(ctx context.Context) error {
	return c.lifecycle.Close(ctx)
}

func (c *pubSubConsumer) consume(ctx context.Context) error {
	// Used by name, without looking it up first: GetSubscription needs
	// pubsub.subscriptions.get, which roles/pubsub.subscriber does not include,
	// so asking would fail a correctly least-privileged service account.
	subscriber := c.client.Subscriber(c.subscription)

	// Unset, this is 1000. The client counts a message as outstanding until its
	// callback returns, so it is also the bound on concurrent handlers.
	subscriber.ReceiveSettings.MaxOutstandingMessages = c.concurrency

	// Held for reading by every running handler. Taking it for writing waits for
	// them, and stopped then turns away any the client starts afterwards.
	var (
		gate    sync.RWMutex
		stopped bool
	)

	received := make(chan error, 1)

	go func() {
		received <- subscriber.Receive(ctx, func(ctx context.Context, m *pubsub.Message) {
			gate.RLock()
			defer gate.RUnlock()

			if stopped {
				m.Nack()

				return
			}

			c.handle(ctx, m)
		})
	}()

	select {
	case err := <-received:
		if err == nil || ctx.Err() != nil {
			return ctx.Err()
		}

		c.instruments.ReceiveFailed(ctx)
		c.o11y.Logger().Error("receiving pub/sub messages", err)

		return errors.Wrapf(err, "receiving from %q", c.subscription)
	case <-ctx.Done():
	}

	gate.Lock()
	stopped = true
	gate.Unlock()

	// What is left is the client sending its last acknowledgements and closing
	// its stream. With the backend unreachable it retries that forever, whatever
	// ctx says, so past a point it is left to finish by itself; closing the
	// provider ends it.
	flushed := time.NewTimer(shutdownGrace)
	defer flushed.Stop()

	select {
	case <-received:
	case <-flushed.C:
		c.o11y.Logger().Info("pub/sub client is still shutting down; no longer waiting for it")
	}

	return ctx.Err()
}

func (c *pubSubConsumer) handle(ctx context.Context, m *pubsub.Message) {
	msg := messagequeue.Message{
		ID:          m.ID,
		Body:        m.Data,
		Attributes:  m.Attributes,
		OrderingKey: m.OrderingKey,
	}
	if m.DeliveryAttempt != nil {
		msg.Attempt = *m.DeliveryAttempt
	}

	// The handler's error has been reported by the time Deliver returns it, and
	// the nack is all the subscription needs to act on it.
	_ = c.deliverer.Deliver(ctx, msg, func(_ context.Context, handlerErr error) error { //nolint:errcheck // see above
		if handlerErr != nil {
			m.Nack()
		} else {
			m.Ack()
		}

		return nil
	})
}

var _ messagequeue.ConsumerProvider = (*ConsumerProvider)(nil)

// ConsumerProvider is the Google Cloud Pub/Sub messagequeue.ConsumerProvider implementation. It is
// exported, and returned by NewPubSubConsumerProvider, so a caller who has chosen
// Google Cloud Pub/Sub can depend on that choice rather than on the interface every
// broker shares.
type ConsumerProvider struct {
	logger          logging.Logger
	tracerProvider  tracing.Provider
	metricsProvider metrics.Provider
	consumerCache   map[string]messagequeue.Consumer
	pubsubClient    *pubsub.Client
	closing         teardown.Once
	consumerCacheMu sync.RWMutex
}

// NewPubSubConsumerProvider returns a ConsumerProvider for the project cfg
// names. It builds the Pub/Sub client the provider reads through, which the
// provider owns and Close closes; it fails if cfg does not validate or the
// client cannot be built.
func NewPubSubConsumerProvider(ctx context.Context, cfg Config, opts ...Option) (*ConsumerProvider, error) {
	o := newOptions(opts)

	client, err := newClient(ctx, cfg, o)
	if err != nil {
		return nil, err
	}

	return &ConsumerProvider{
		logger:          logging.EnsureLogger(o.logger),
		tracerProvider:  o.tracerProvider,
		metricsProvider: o.metricsProvider,
		pubsubClient:    client,
		consumerCache:   map[string]messagequeue.Consumer{},
	}, nil
}

// Close closes the Pub/Sub client the provider built. Every consumer it
// returned reads through that client, so none of them can consume afterwards.
func (p *ConsumerProvider) Close() {
	if err := p.Shutdown(context.Background()); err != nil {
		p.logger.Error("closing pubsub connection", err)
	}
}

// Shutdown is Close under the name a do container calls, and it
// stops waiting when ctx is done. It returns the error that Close only logs.
func (p *ConsumerProvider) Shutdown(ctx context.Context) error {
	return p.closing.Do(ctx, p.pubsubClient.Close)
}

// NewConsumer returns a Consumer for the subscription named after topic. It does
// not check that the subscription exists; Consume reports one that does not.
func (p *ConsumerProvider) NewConsumer(_ context.Context, topic string, handler messagequeue.Handler, opts ...messagequeue.ConsumerOption) (messagequeue.Consumer, error) {
	if topic == "" {
		return nil, messagequeue.ErrEmptyTopicName
	}

	o, err := messagequeue.NewConsumerOptions(opts...)
	if err != nil {
		return nil, err
	}

	logger := logging.EnsureLogger(p.logger.Clone())

	// The cache is keyed on the subscription rather than on the topic as given,
	// because a topic has two spellings and one subscription.
	subscription := subscriptionNameForTopic(p.pubsubClient.Project(), topic)

	p.consumerCacheMu.Lock()
	defer p.consumerCacheMu.Unlock()
	if _, ok := p.consumerCache[subscription]; ok {
		return nil, errors.Wrapf(messagequeue.ErrConsumerAlreadyRegistered, "topic %q", topic)
	}

	var c *pubSubConsumer

	c, err = buildPubSubConsumer(logger, p.tracerProvider, p.metricsProvider, p.pubsubClient, topic, subscription, handler, o, func() {
		topics.Evict[messagequeue.Consumer](&p.consumerCacheMu, p.consumerCache, subscription, c)
	})
	if err != nil {
		return nil, err
	}
	p.consumerCache[subscription] = c

	return c, nil
}
