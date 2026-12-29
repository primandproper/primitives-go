package redis

import (
	"context"
	"fmt"
	"io"
	"sync"

	platformerrors "github.com/primandproper/primitives-go/v3/errors"
	"github.com/primandproper/primitives-go/v3/internal/redisclient"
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

	"github.com/redis/go-redis/v9"
)

type (
	subscriptionProvider interface {
		Subscribe(ctx context.Context, channels ...string) *redis.PubSub
	}

	channelProvider interface {
		Channel(...redis.ChannelOption) <-chan *redis.Message
		Close() error
	}

	redisConsumer struct {
		deliverer    *consuming.Deliverer
		lifecycle    *consuming.Lifecycle
		subscription channelProvider
		concurrency  int
	}
)

var _ messagequeue.Consumer = (*redisConsumer)(nil)

func provideRedisConsumer(ctx context.Context, logger logging.Logger, tracerProvider tracing.Provider, metricsProvider metrics.Provider, redisClient subscriptionProvider, topic string, handler messagequeue.Handler, opts *messagequeue.ConsumerOptions, evict func()) (*redisConsumer, error) {
	instruments, err := mqmetrics.NewConsumer(metricsProvider, topic)
	if err != nil {
		return nil, err
	}

	subscription := redisClient.Subscribe(ctx, topic)

	// Block until Redis confirms the SUBSCRIBE has been registered on the
	// server. Without this, a publisher racing us would silently drop the
	// first message — Redis pub/sub does not buffer for late subscribers.
	// See go-redis's own Subscribe doc comment for the rationale.
	if _, err = subscription.Receive(ctx); err != nil {
		if closeErr := subscription.Close(); closeErr != nil {
			logger.Error("closing unconfirmed redis subscription", closeErr)
		}

		return nil, fmt.Errorf("confirming redis subscription to %q: %w", topic, err)
	}

	logger.Debug("subscribed to topic!")

	o11y := observability.NewObserverWithValues(fmt.Sprintf("%s_consumer", topic), logger, tracerProvider, map[string]any{keys.TopicKey: topic})

	return newRedisConsumer(o11y, instruments, subscription, handler, opts, evict), nil
}

func newRedisConsumer(o11y observability.Observer, instruments *mqmetrics.Consumer, subscription channelProvider, handler messagequeue.Handler, opts *messagequeue.ConsumerOptions, evict func()) *redisConsumer {
	return &redisConsumer{
		subscription: subscription,
		concurrency:  opts.Concurrency,
		deliverer: &consuming.Deliverer{
			O11y:         o11y,
			Instruments:  instruments,
			Handler:      handler,
			ErrorHandler: opts.ErrorHandler,
		},
		// The subscription is live from construction, so it is closed whether or
		// not Consume ever ran, rather than leaked on the server.
		lifecycle: consuming.NewLifecycle(func() {
			if err := subscription.Close(); err != nil {
				o11y.Logger().Error("closing redis subscription", err)
			}
		}, evict),
	}
}

// Consume hands messages to the handler until ctx is done or the subscription
// is closed underneath it.
func (r *redisConsumer) Consume(ctx context.Context) error {
	return r.lifecycle.Run(ctx, r.consume)
}

// Close unsubscribes and releases the topic.
func (r *redisConsumer) Close(ctx context.Context) error {
	return r.lifecycle.Close(ctx)
}

func (r *redisConsumer) consume(ctx context.Context) error {
	handlers := consuming.NewLimiter(r.concurrency)
	defer handlers.Wait()

	subChan := r.subscription.Channel()

	for {
		if err := handlers.Acquire(ctx); err != nil {
			return err
		}

		select {
		case <-ctx.Done():
			return ctx.Err()
		case msg, ok := <-subChan:
			if !ok {
				// go-redis closes this channel when the PubSub is closed; a receive on a
				// closed channel yields a nil *Message that would panic on msg.Payload.
				return platformerrors.New("redis subscription was closed")
			}

			handlers.Go(func() {
				// There is nobody to tell the outcome: pub/sub has no
				// acknowledgement, and Deliver has already reported a failure.
				_ = r.deliverer.Deliver(ctx, unframe(msg.Payload), func(context.Context, error) error { return nil }) //nolint:errcheck // see above
			})
		}
	}
}

var _ messagequeue.ConsumerProvider = (*ConsumerProvider)(nil)

// ConsumerProvider is the Redis messagequeue.ConsumerProvider implementation. It is
// exported, and returned by NewRedisConsumerProvider, so a caller who has chosen
// Redis can depend on that choice rather than on the interface every
// broker shares.
type ConsumerProvider struct {
	o11y            observability.Observer
	tracerProvider  tracing.Provider
	metricsProvider metrics.Provider
	redisClient     subscriptionProvider
	consumerCache   map[string]messagequeue.Consumer
	closing         teardown.Once
	consumerCacheMu sync.RWMutex
}

// NewRedisConsumerProvider returns a ConsumerProvider for a given address.
//
// It takes a context and reports an error so that the config's own
// ValidateWithContext runs here, and so that an address list redisclient
// refuses is a startup error. Without either, a config naming no
// QueueAddresses built cleanly and the provider came back holding a nil
// client — which nothing noticed until the first Ping panicked.
//
//nolint:gocritic // hugeParam: taking Config by pointer would break every caller, and this runs once
func NewRedisConsumerProvider(ctx context.Context, cfg Config, opts ...Option) (*ConsumerProvider, error) {
	if err := cfg.ValidateWithContext(ctx); err != nil {
		return nil, platformerrors.Wrap(err, "validating redis consumer config")
	}

	o := newOptions(opts)
	o11y := observability.NewObserver("redis_consumer_provider", o.logger, o.tracerProvider)
	o11y.Logger().WithValue("queue_addresses", cfg.QueueAddresses).
		WithValue(keys.UsernameKey, cfg.Username).
		WithValue("password_empty", cfg.Password == "").Info("setting up redis consumer")

	client, err := redisclient.New(redisclient.Config{
		Username:  cfg.Username,
		Password:  cfg.Password.Reveal(),
		Addresses: cfg.QueueAddresses,
		Cluster:   cfg.Cluster,
		TLS:       cfg.TLS,
		DB:        cfg.DB,
	})
	if err != nil {
		return nil, platformerrors.Wrap(err, "building redis client")
	}

	return &ConsumerProvider{
		o11y:            o11y,
		tracerProvider:  o.tracerProvider,
		metricsProvider: o.metricsProvider,
		redisClient:     client,
		consumerCache:   map[string]messagequeue.Consumer{},
	}, nil
}

// Close closes the shared Redis client, mirroring the publisher provider. Consumers
// close their own subscriptions, when they are closed or their Consume returns.
func (p *ConsumerProvider) Close() {
	if err := p.Shutdown(context.Background()); err != nil {
		p.o11y.Logger().Error("closing redis consumer client", err)
	}
}

// Shutdown is Close under the name a do container calls, and it
// stops waiting when ctx is done. It returns the error that Close only logs.
func (p *ConsumerProvider) Shutdown(ctx context.Context) error {
	return p.closing.Do(ctx, func() error {
		if closer, ok := p.redisClient.(io.Closer); ok {
			return closer.Close()
		}

		return nil
	})
}

// NewConsumer returns a Consumer for a given topic.
func (p *ConsumerProvider) NewConsumer(ctx context.Context, topic string, handler messagequeue.Handler, opts ...messagequeue.ConsumerOption) (messagequeue.Consumer, error) {
	logger := p.o11y.Logger().WithValue(keys.TopicKey, topic)

	if topic == "" {
		return nil, messagequeue.ErrEmptyTopicName
	}

	o, err := messagequeue.NewConsumerOptions(opts...)
	if err != nil {
		return nil, err
	}

	p.consumerCacheMu.RLock()
	_, exists := p.consumerCache[topic]
	p.consumerCacheMu.RUnlock()

	if exists {
		return nil, platformerrors.Wrapf(messagequeue.ErrConsumerAlreadyRegistered, "topic %q", topic)
	}

	// Build the consumer outside the cache lock — provideRedisConsumer now
	// does a network RTT waiting for SUBSCRIBE confirmation, and we don't
	// want to serialize that behind the mutex.
	var c *redisConsumer

	c, err = provideRedisConsumer(ctx, logger, p.tracerProvider, p.metricsProvider, p.redisClient, topic, handler, o, func() {
		topics.Evict[messagequeue.Consumer](&p.consumerCacheMu, p.consumerCache, topic, c)
	})
	if err != nil {
		return nil, err
	}

	p.consumerCacheMu.Lock()
	defer p.consumerCacheMu.Unlock()
	// Re-check in case a concurrent caller beat us to it. If so, close the
	// subscription we just opened so the losing racer's live subscription doesn't leak.
	if _, ok := p.consumerCache[topic]; ok {
		if err = c.subscription.Close(); err != nil {
			logger.Error("closing redundant redis subscription", err)
		}

		return nil, platformerrors.Wrapf(messagequeue.ErrConsumerAlreadyRegistered, "topic %q", topic)
	}
	p.consumerCache[topic] = c

	return c, nil
}
