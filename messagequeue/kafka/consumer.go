package kafka

import (
	"context"
	"fmt"
	"sync"

	platformerrors "github.com/primandproper/primitives-go/v3/errors"
	"github.com/primandproper/primitives-go/v3/messagequeue"
	"github.com/primandproper/primitives-go/v3/messagequeue/internal/consuming"
	"github.com/primandproper/primitives-go/v3/messagequeue/internal/mqmetrics"
	"github.com/primandproper/primitives-go/v3/messagequeue/internal/receivewait"
	"github.com/primandproper/primitives-go/v3/messagequeue/internal/topics"
	"github.com/primandproper/primitives-go/v3/observability"
	"github.com/primandproper/primitives-go/v3/observability/keys"
	"github.com/primandproper/primitives-go/v3/observability/logging"
	"github.com/primandproper/primitives-go/v3/observability/metrics"
	"github.com/primandproper/primitives-go/v3/observability/tracing"

	"github.com/segmentio/kafka-go"
)

type (
	kafkaReader interface {
		FetchMessage(ctx context.Context) (kafka.Message, error)
		CommitMessages(ctx context.Context, msgs ...kafka.Message) error
		Close() error
	}

	kafkaConsumer struct {
		o11y        observability.Observer
		instruments *mqmetrics.Consumer
		deliverer   *consuming.Deliverer
		lifecycle   *consuming.Lifecycle
		reader      kafkaReader
		concurrency int
	}
)

var _ messagequeue.Consumer = (*kafkaConsumer)(nil)

// laneBuffer is how many fetched messages a concurrent consumer queues per lane.
// Fetches arrive in runs from one partition, so without a queue the first run
// would hold up every other lane.
const laneBuffer = 64

func newKafkaConsumer(o11y observability.Observer, instruments *mqmetrics.Consumer, reader kafkaReader, handler messagequeue.Handler, opts *messagequeue.ConsumerOptions, evict func()) *kafkaConsumer {
	return &kafkaConsumer{
		o11y:        o11y,
		instruments: instruments,
		reader:      reader,
		concurrency: opts.Concurrency,
		deliverer: &consuming.Deliverer{
			O11y:         o11y,
			Instruments:  instruments,
			Handler:      handler,
			ErrorHandler: opts.ErrorHandler,
		},
		// The reader owns network connections and consumer-group membership, from
		// construction on, so it is closed whether or not Consume ever ran.
		lifecycle: consuming.NewLifecycle(func() {
			if err := reader.Close(); err != nil {
				o11y.Logger().Error("closing kafka reader", err)
			}
		}, evict),
	}
}

func provideKafkaConsumer(logger logging.Logger, tracerProvider tracing.Provider, metricsProvider metrics.Provider, dialer *kafka.Dialer, brokers []string, groupID, topic string, handler messagequeue.Handler, opts *messagequeue.ConsumerOptions, evict func()) (*kafkaConsumer, error) {
	instruments, err := mqmetrics.NewConsumer(metricsProvider, topic)
	if err != nil {
		return nil, err
	}

	reader := kafka.NewReader(kafka.ReaderConfig{
		Dialer:  dialer,
		Brokers: brokers,
		GroupID: groupID,
		Topic:   topic,
	})

	o11y := observability.NewObserverWithValues(fmt.Sprintf("%s_consumer", topic), logger, tracerProvider, map[string]any{keys.TopicKey: topic})

	return newKafkaConsumer(o11y, instruments, reader, handler, opts, evict), nil
}

// Consume reads messages from Kafka and hands them to the handler. A handler
// error stops it and is what it returns.
func (c *kafkaConsumer) Consume(ctx context.Context) error {
	return c.lifecycle.Run(ctx, c.consume)
}

// Close stops the consumer, leaves the group, and releases the topic.
func (c *kafkaConsumer) Close(ctx context.Context) error {
	return c.lifecycle.Close(ctx)
}

// consume fetches on this goroutine and handles on one goroutine per lane. A
// partition belongs to one lane for the consumer's life, so its messages are
// handled and committed in offset order however many lanes there are.
func (c *kafkaConsumer) consume(ctx context.Context) error {
	// Canceled with the handler error that stops the consumer. Handlers and
	// commits run on ctx instead, so that one partition's failure does not cancel
	// the messages of the others.
	fetchCtx, stop := context.WithCancelCause(ctx)
	defer stop(nil)

	buffer := 0
	if c.concurrency > 1 {
		buffer = laneBuffer
	}

	var wg sync.WaitGroup

	lanes := make([]chan kafka.Message, c.concurrency)
	for i := range lanes {
		lane := make(chan kafka.Message, buffer)
		lanes[i] = lane

		wg.Go(func() {
			for msg := range lane {
				// Whatever is still queued is uncommitted, and redelivered.
				if fetchCtx.Err() != nil {
					return
				}

				if err := c.handle(ctx, msg); err != nil {
					stop(err)

					return
				}
			}
		})
	}

	c.fetch(fetchCtx, lanes)

	for _, lane := range lanes {
		close(lane)
	}

	wg.Wait()

	return context.Cause(fetchCtx)
}

// fetch hands messages to lanes until ctx is done.
func (c *kafkaConsumer) fetch(ctx context.Context, lanes []chan kafka.Message) {
	backoff := receivewait.New(nil, nil)

	// Lanes are given out in the order partitions are first seen, so that as many
	// partitions as there are lanes never share one.
	assigned := map[int]chan kafka.Message{}

	for {
		msg, err := c.reader.FetchMessage(ctx)
		if err != nil {
			if ctx.Err() != nil {
				return
			}

			c.instruments.ReceiveFailed(ctx)
			c.o11y.Logger().Error("fetching kafka message", err)
			// Back off before refetching; see the receivewait package for what a
			// loop with no wait here costs, and why the schedule is shared with
			// every other consumer rather than chosen per broker.
			if backoff.Wait(ctx) != nil {
				return
			}

			continue
		}

		backoff.Reset()

		lane, ok := assigned[msg.Partition]
		if !ok {
			lane = lanes[len(assigned)%len(lanes)]
			assigned[msg.Partition] = lane
		}

		select {
		case lane <- msg:
		case <-ctx.Done():
			return
		}
	}
}

// handle runs one message, committing its offset only if the handler succeeded.
//
// Kafka commits are cumulative by offset, so committing a later message would
// advance the group past a failed one and lose it. The error returned here
// therefore stops the consumer, leaving the offset uncommitted for redelivery.
func (c *kafkaConsumer) handle(ctx context.Context, msg kafka.Message) error { //nolint:gocritic // kafka-go passes messages by value throughout
	err := c.deliverer.Deliver(ctx, toMessage(&msg), func(ctx context.Context, handlerErr error) error {
		if handlerErr != nil {
			return nil //nolint:nilerr // settling did not fail, and Deliver returns the handler's error itself
		}

		return platformerrors.Wrap(c.reader.CommitMessages(ctx, msg), "committing message")
	})

	return platformerrors.Wrapf(err, "handling message at partition %d offset %d", msg.Partition, msg.Offset)
}

func toMessage(msg *kafka.Message) messagequeue.Message {
	attributes := make(map[string]string, len(msg.Headers))
	for i := range msg.Headers {
		header := &msg.Headers[i]
		attributes[header.Key] = string(header.Value)
	}

	return messagequeue.Message{
		ID:          fmt.Sprintf("%s/%d/%d", msg.Topic, msg.Partition, msg.Offset),
		Body:        msg.Value,
		Attributes:  attributes,
		OrderingKey: string(msg.Key),
	}
}

// ConsumerProvider is the Kafka messagequeue.ConsumerProvider implementation. It is
// exported, and returned by NewKafkaConsumerProvider, so a caller who has chosen
// Kafka can depend on that choice rather than on the interface every
// broker shares.
type ConsumerProvider struct {
	logger          logging.Logger
	tracerProvider  tracing.Provider
	metricsProvider metrics.Provider
	consumerCache   map[string]messagequeue.Consumer
	dialer          *kafka.Dialer
	connectionErr   error
	groupID         string
	brokers         []string
	consumerCacheMu sync.RWMutex
}

var _ messagequeue.ConsumerProvider = (*ConsumerProvider)(nil)

// NewKafkaConsumerProvider returns a ConsumerProvider backed by Kafka.
//
// It does not fail. TLS or SASL settings it cannot use, such as a CA file that is
// not there, are reported by NewConsumer.
//
//nolint:gocritic // hugeParam: taking Config by pointer would break every caller, and this runs once
func NewKafkaConsumerProvider(cfg Config, opts ...Option) *ConsumerProvider {
	o := newOptions(opts)
	logger := logging.EnsureLogger(o.logger)
	logger.WithValue("brokers", cfg.Brokers).WithValue("group_id", cfg.GroupID).Info("setting up kafka consumer")

	provider := &ConsumerProvider{
		logger:          logger,
		tracerProvider:  o.tracerProvider,
		metricsProvider: o.metricsProvider,
		brokers:         cfg.Brokers,
		groupID:         cfg.GroupID,
		consumerCache:   map[string]messagequeue.Consumer{},
	}

	conn, err := newConnection(&cfg, o)
	if err != nil {
		provider.connectionErr = err
	} else {
		provider.dialer = conn.dialer
	}

	return provider
}

// Close is a no-op: each consumer owns its Kafka reader and closes it when it is
// closed or its Consume returns, so the provider holds no resource of its own.
func (p *ConsumerProvider) Close() {}

// Shutdown is Close under the name a do container calls.
func (p *ConsumerProvider) Shutdown(context.Context) error {
	p.Close()

	return nil
}

// NewConsumer returns a Consumer for the given topic.
func (p *ConsumerProvider) NewConsumer(_ context.Context, topic string, handler messagequeue.Handler, opts ...messagequeue.ConsumerOption) (messagequeue.Consumer, error) {
	if topic == "" {
		return nil, messagequeue.ErrEmptyTopicName
	}

	if p.connectionErr != nil {
		return nil, platformerrors.Wrap(p.connectionErr, "configuring kafka connection")
	}

	o, err := messagequeue.NewConsumerOptions(opts...)
	if err != nil {
		return nil, err
	}

	p.consumerCacheMu.Lock()
	defer p.consumerCacheMu.Unlock()

	// Returning the cached consumer would hand this caller someone else's
	// handler. Closing that consumer is what makes room for this one.
	if _, ok := p.consumerCache[topic]; ok {
		return nil, platformerrors.Wrapf(messagequeue.ErrConsumerAlreadyRegistered, "topic %q", topic)
	}

	var c *kafkaConsumer

	c, err = provideKafkaConsumer(p.logger, p.tracerProvider, p.metricsProvider, p.dialer, p.brokers, p.groupID, topic, handler, o, func() {
		topics.Evict[messagequeue.Consumer](&p.consumerCacheMu, p.consumerCache, topic, c)
	})
	if err != nil {
		return nil, err
	}

	p.consumerCache[topic] = c

	return c, nil
}
