package pubsub

import (
	"context"
	"fmt"
	"strings"
	"sync"
	"time"

	"github.com/primandproper/primitives-go/v3/encoding"
	"github.com/primandproper/primitives-go/v3/internal/teardown"
	"github.com/primandproper/primitives-go/v3/messagequeue"
	"github.com/primandproper/primitives-go/v3/messagequeue/internal/mqmetrics"
	"github.com/primandproper/primitives-go/v3/messagequeue/internal/publishing"
	"github.com/primandproper/primitives-go/v3/messagequeue/internal/topics"
	"github.com/primandproper/primitives-go/v3/observability"
	"github.com/primandproper/primitives-go/v3/observability/keys"
	"github.com/primandproper/primitives-go/v3/observability/logging"
	"github.com/primandproper/primitives-go/v3/observability/metrics"
	"github.com/primandproper/primitives-go/v3/observability/tracing"

	"cloud.google.com/go/pubsub/v2"
)

type (
	messagePublisher interface {
		Stop()
		Publish(context.Context, *pubsub.Message) *pubsub.PublishResult
		ResumePublish(orderingKey string)
	}

	// publishResult is what this package needs of a *pubsub.PublishResult.
	publishResult interface {
		Ready() <-chan struct{}
		Get(ctx context.Context) (serverID string, err error)
	}

	pubSubPublisher struct {
		o11y        observability.Observer
		encoder     encoding.ClientEncoder
		publisher   messagePublisher
		instruments *mqmetrics.Publisher
		evict       func()
	}
)

// buildPubSubPublisher provides a Pub/Sub-backed pubSubPublisher.
func buildPubSubPublisher(logger logging.Logger, pubsubClient *pubsub.Publisher, tracerProvider tracing.Provider, metricsProvider metrics.Provider, topic string, evict func()) (*pubSubPublisher, error) {
	instruments, err := mqmetrics.NewPublisher(metricsProvider, topic)
	if err != nil {
		return nil, err
	}

	return &pubSubPublisher{
		encoder:     encoding.NewClientEncoder(encoding.ContentTypeJSON, encoding.WithLogger(logger), encoding.WithTracerProvider(tracerProvider)),
		o11y:        observability.NewObserverWithValues(fmt.Sprintf("%s_publisher", topic), logger, tracerProvider, map[string]any{keys.TopicKey: topic}),
		publisher:   pubsubClient,
		instruments: instruments,
		evict:       evict,
	}, nil
}

var _ messagequeue.Publisher = (*pubSubPublisher)(nil)

// Stop sends what is still queued, stops the publisher, and releases the topic.
func (p *pubSubPublisher) Stop() {
	// Evicted first, so nobody is handed a publisher that is stopping.
	p.evict()
	p.publisher.Stop()
}

var _ messagequeue.PublisherProvider = (*PublisherProvider)(nil)

// PublisherProvider is the Google Cloud Pub/Sub messagequeue.PublisherProvider implementation. It is
// exported, and returned by NewPubSubPublisherProvider, so a caller who has chosen
// Google Cloud Pub/Sub can depend on that choice rather than on the interface every
// broker shares.
type PublisherProvider struct {
	logger            logging.Logger
	tracerProvider    tracing.Provider
	metricsProvider   metrics.Provider
	publisherCache    map[string]messagequeue.Publisher
	pubsubClient      *pubsub.Client
	projectID         string
	closing           teardown.Once
	publisherCacheHat sync.RWMutex
}

// NewPubSubPublisherProvider returns a PublisherProvider for the project cfg
// names, which also qualifies short topic names. It builds the Pub/Sub client
// the provider publishes through, which the provider owns and Close closes; it
// fails if cfg does not validate or the client cannot be built.
func NewPubSubPublisherProvider(ctx context.Context, cfg Config, opts ...Option) (*PublisherProvider, error) {
	o := newOptions(opts)

	client, err := newClient(ctx, cfg, o)
	if err != nil {
		return nil, err
	}

	return &PublisherProvider{
		logger:          logging.EnsureLogger(o.logger),
		pubsubClient:    client,
		publisherCache:  map[string]messagequeue.Publisher{},
		tracerProvider:  o.tracerProvider,
		metricsProvider: o.metricsProvider,
		projectID:       cfg.ProjectID,
	}, nil
}

// Ping is a no-op for GCP Pub/Sub (managed service).
func (p *PublisherProvider) Ping(context.Context) error { return nil }

// Close closes the Pub/Sub client the provider built. Every publisher it
// returned publishes through that client, so none of them can publish
// afterwards.
func (p *PublisherProvider) Close() {
	if err := p.Shutdown(context.Background()); err != nil {
		p.logger.Error("closing pubsub connection", err)
	}
}

// Shutdown is Close under the name a do container calls, and it
// stops waiting when ctx is done. It returns the error that Close only logs.
func (p *PublisherProvider) Shutdown(ctx context.Context) error {
	return p.closing.Do(ctx, p.pubsubClient.Close)
}

// qualifyTopicName ensures the topic name is fully qualified (projects/{project}/topics/{topic}).
func (p *PublisherProvider) qualifyTopicName(topicName string) string {
	if strings.HasPrefix(topicName, "projects/") {
		return topicName
	}
	return fmt.Sprintf("projects/%s/topics/%s", p.projectID, topicName)
}

// NewPublisher returns a pubSubPublisher for a given topic.
func (p *PublisherProvider) NewPublisher(ctx context.Context, topicName string) (messagequeue.Publisher, error) {
	if topicName == "" {
		return nil, messagequeue.ErrEmptyTopicName
	}

	qualifiedName := p.qualifyTopicName(topicName)

	logger := logging.EnsureLogger(p.logger.Clone())

	p.publisherCacheHat.Lock()
	defer p.publisherCacheHat.Unlock()
	if cachedPub, ok := p.publisherCache[qualifiedName]; ok {
		return cachedPub, nil
	}

	// Use Publisher directly with the qualified topic name. This avoids needing
	// pubsub.topics.get (TopicAdminClient.GetTopic); pubsub.topics.publish is sufficient.
	publisher := p.pubsubClient.Publisher(qualifiedName)

	// Without this the client rejects any message carrying an ordering key
	// before it reaches the wire, so messagequeue.WithOrderingKey would fail
	// rather than order. Turning it on costs nothing for messages that carry no
	// key: the client bundles those under the empty key, which it schedules
	// exactly as it does with ordering off.
	publisher.EnableMessageOrdering = true

	var (
		pub *pubSubPublisher
		err error
	)

	pub, err = buildPubSubPublisher(logger, publisher, p.tracerProvider, p.metricsProvider, qualifiedName, func() {
		topics.Evict[messagequeue.Publisher](&p.publisherCacheHat, p.publisherCache, qualifiedName, pub)
	})
	if err != nil {
		return nil, err
	}
	p.publisherCache[qualifiedName] = pub

	return pub, nil
}

// Publish publishes a message to the topic and blocks until the server has
// assigned it an ID, or until ctx is done. In the second case the client still
// holds the message, and may yet send it.
//
// messagequeue.WithOrderingKey becomes the message's OrderingKey. Pub/Sub then
// holds the key's messages to the order they were published, provided the
// subscription reading them was created with message ordering enabled —
// provisioning that subscription is outside this package, like the subscription
// itself.
func (p *pubSubPublisher) Publish(ctx context.Context, data any, opts ...messagequeue.PublishOption) error {
	ctx, op := p.o11y.Begin(ctx)
	defer op.End()

	startTime := time.Now()

	o := messagequeue.NewPublishOptions(opts...)

	body, err := publishing.Body(ctx, p.encoder, data)
	if err != nil {
		p.instruments.Failed(ctx)
		return observability.PrepareError(err, op.Span(), "encoding topic message")
	}

	op.Set(keys.LengthKey, len(body))

	msg := &pubsub.Message{
		Data:        body,
		Attributes:  publishing.Attributes(ctx, o.Attributes),
		OrderingKey: o.OrderingKey,
	}
	if o.OrderingKey != "" {
		op.SpanOnly(messagequeue.OrderingKeyAttribute, o.OrderingKey)
	}

	result := p.publisher.Publish(ctx, msg)

	// Get blocks until the server has assigned an ID, the publish has failed, or
	// ctx is done. The client gives a publish 60 seconds whatever ctx says, so
	// waiting on Ready first would ignore a shorter deadline.
	serverID, err := result.Get(ctx)
	if err != nil {
		// A failed publish on an ordering key pauses that key: the client
		// refuses every later message for it until ResumePublish is called, so
		// that a message cannot jump ahead of a predecessor that never landed.
		// That guard is for the client's asynchronous API, where later messages
		// are already queued when the failure arrives. Publish here is
		// synchronous and hands the error straight back, so nothing is queued
		// behind this message and the caller is the one deciding what happens
		// next — leaving the key paused would turn one transient failure into a
		// permanently dead key that no error message explains.
		if o.OrderingKey != "" {
			p.resume(ctx, result, o.OrderingKey)
		}

		p.instruments.Failed(ctx)

		return op.Error(err, "publishing pubsub message")
	}

	op.SpanOnly("message_id", serverID)

	p.instruments.Published(ctx, startTime)

	op.Logger().Debug("published message")

	return nil
}

// resume unpauses key if result's publish failed. A caller that ran out of time
// leaves a publish still in flight, whose failure would pause the key after
// Publish had returned, so that one is waited for in the background; the client
// bounds how long that takes.
func (p *pubSubPublisher) resume(ctx context.Context, result publishResult, key string) {
	select {
	case <-result.Ready():
		p.publisher.ResumePublish(key)
	default:
		go func() {
			<-result.Ready()

			if _, err := result.Get(context.WithoutCancel(ctx)); err != nil {
				p.publisher.ResumePublish(key)
			}
		}()
	}
}

// PublishAsync publishes a message, logging a failure instead of returning it.
func (p *pubSubPublisher) PublishAsync(ctx context.Context, data any, opts ...messagequeue.PublishOption) {
	if err := p.Publish(ctx, data, opts...); err != nil {
		p.o11y.Logger().Error("publishing message", err)
	}
}
