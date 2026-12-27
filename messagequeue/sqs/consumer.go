package sqs

import (
	"context"
	"fmt"
	"strconv"
	"strings"
	"sync"

	"github.com/primandproper/primitives-go/v3/errors"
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

	"github.com/aws/aws-sdk-go-v2/aws"
	"github.com/aws/aws-sdk-go-v2/config"
	"github.com/aws/aws-sdk-go-v2/service/sqs"
	"github.com/aws/aws-sdk-go-v2/service/sqs/types"
)

const longPollWaitSeconds = 20

type (
	messageReceiver interface {
		ReceiveMessage(ctx context.Context, input *sqs.ReceiveMessageInput, optFns ...func(*sqs.Options)) (*sqs.ReceiveMessageOutput, error)
		DeleteMessage(ctx context.Context, input *sqs.DeleteMessageInput, optFns ...func(*sqs.Options)) (*sqs.DeleteMessageOutput, error)
		ChangeMessageVisibilityBatch(ctx context.Context, input *sqs.ChangeMessageVisibilityBatchInput, optFns ...func(*sqs.Options)) (*sqs.ChangeMessageVisibilityBatchOutput, error)
		GetQueueAttributes(ctx context.Context, input *sqs.GetQueueAttributesInput, optFns ...func(*sqs.Options)) (*sqs.GetQueueAttributesOutput, error)
	}

	sqsConsumer struct {
		o11y        observability.Observer
		instruments *mqmetrics.Consumer
		deliverer   *consuming.Deliverer
		lifecycle   *consuming.Lifecycle
		receiver    messageReceiver
		held        *heldMessages
		queueURL    string
		cfg         Config
		concurrency int
	}
)

var _ messagequeue.Consumer = (*sqsConsumer)(nil)

// instrumentName renders a queue URL as an identifier fit for an instrumentation
// scope: the last path segment, with anything outside [A-Za-z0-9_.-] replaced.
//
// The instruments themselves no longer need it — they carry constant names and
// take the queue URL as an attribute, where a colon and a slash are ordinary
// characters. This is the hazard SQS documented against itself and the other
// three brokers did not; naming the instruments once removed it for all four.
func instrumentName(queueURL string) string {
	name := queueURL
	if idx := strings.LastIndex(name, "/"); idx >= 0 {
		name = name[idx+1:]
	}

	if name == "" {
		return "sqs"
	}

	return strings.Map(func(r rune) rune {
		switch {
		case r >= 'a' && r <= 'z', r >= 'A' && r <= 'Z', r >= '0' && r <= '9', r == '_', r == '.', r == '-':
			return r
		default:
			return '_'
		}
	}, name)
}

func provideSQSConsumer(
	logger logging.Logger,
	tracerProvider tracing.Provider,
	metricsProvider metrics.Provider,
	receiver messageReceiver,
	queueURL string,
	cfg Config,
	handler messagequeue.Handler,
	opts *messagequeue.ConsumerOptions,
	evict func(),
) (*sqsConsumer, error) {
	instruments, err := mqmetrics.NewConsumer(metricsProvider, queueURL)
	if err != nil {
		return nil, err
	}

	// The queue URL, not the instrument name: the value identifies the queue
	// for a reader, while instrumentName only has to satisfy OpenTelemetry.
	o11y := observability.NewObserverWithValues(fmt.Sprintf("%s_consumer", instrumentName(queueURL)), logger, tracerProvider, map[string]any{keys.TopicKey: queueURL})

	return &sqsConsumer{
		o11y:        o11y,
		receiver:    receiver,
		queueURL:    queueURL,
		instruments: instruments,
		held:        newHeldMessages(o11y, receiver, queueURL, cfg),
		cfg:         cfg,
		concurrency: opts.Concurrency,
		deliverer: &consuming.Deliverer{
			O11y:         o11y,
			Instruments:  instruments,
			Handler:      handler,
			ErrorHandler: opts.ErrorHandler,
		},
		lifecycle: consuming.NewLifecycle(nil, evict),
	}, nil
}

// Consume polls the queue and hands messages to the handler until ctx is done.
// A message whose handler succeeds is deleted; one whose handler fails is left,
// and comes back after its visibility timeout. Received messages the consumer
// stops before handling are given back to the queue at once.
func (c *sqsConsumer) Consume(ctx context.Context) error {
	return c.lifecycle.Run(ctx, c.consume)
}

// Close stops the consumer and releases the topic.
func (c *sqsConsumer) Close(ctx context.Context) error {
	return c.lifecycle.Close(ctx)
}

func (c *sqsConsumer) consume(ctx context.Context) error {
	// Runs after the handlers have returned, so that what is still held by then
	// is what no handler was given.
	defer c.held.release(ctx)

	handlers := consuming.NewLimiter(c.concurrency)
	defer handlers.Wait()

	backoff := receivewait.New(nil, nil)

	for {
		// Before the receive, because receiving starts the visibility timeout of
		// everything received.
		if err := handlers.Acquire(ctx); err != nil {
			return err
		}

		c.held.ensureHeartbeat(ctx)

		output, err := c.receiver.ReceiveMessage(ctx, &sqs.ReceiveMessageInput{
			QueueUrl:              aws.String(c.queueURL),
			MaxNumberOfMessages:   int32(c.cfg.MaxMessages),
			VisibilityTimeout:     wholeSeconds(c.cfg.VisibilityTimeout.Duration()),
			WaitTimeSeconds:       longPollWaitSeconds,
			MessageAttributeNames: []string{"All"},
			MessageSystemAttributeNames: []types.MessageSystemAttributeName{
				types.MessageSystemAttributeNameApproximateReceiveCount,
				types.MessageSystemAttributeNameMessageGroupId,
			},
		})
		if err != nil {
			handlers.Release()

			if ctx.Err() != nil {
				return ctx.Err()
			}

			c.instruments.ReceiveFailed(ctx)
			c.o11y.Logger().Error("receiving SQS messages", err)

			// Long polling normally paces this loop, but a receive that fails
			// returns immediately; see the receivewait package for what a loop
			// with no wait here costs.
			if err = backoff.Wait(ctx); err != nil {
				return err
			}

			continue
		}

		backoff.Reset()

		lanes := groupLanes(output.Messages)
		if len(lanes) == 0 {
			handlers.Release()

			continue
		}

		// All of them, and not only the ones about to be handled: the last of a
		// batch waits, hidden, for all the others.
		for _, lane := range lanes {
			c.held.add(lane...)
		}

		for i, lane := range lanes {
			// The first lane runs in the slot acquired above.
			if i > 0 {
				if err = handlers.Acquire(ctx); err != nil {
					return err
				}
			}

			handlers.Go(func() {
				for _, msg := range lane {
					// A stopped consumer leaves the rest to be redelivered.
					if ctx.Err() != nil {
						return
					}

					c.handle(ctx, msg)
				}
			})
		}
	}
}

// groupLanes splits a batch into runs that may be handled concurrently. Messages
// of one message group stay together, in order; every other message is alone. SQS
// withholds a FIFO group while any of it is in flight, so a batch is the only
// place two messages of one group can meet.
func groupLanes(messages []types.Message) [][]*types.Message {
	lanes := make([][]*types.Message, 0, len(messages))
	groups := map[string]int{}

	for i := range messages {
		msg := &messages[i]
		if msg.Body == nil {
			continue
		}

		group := msg.Attributes[string(types.MessageSystemAttributeNameMessageGroupId)]
		if group == "" {
			lanes = append(lanes, []*types.Message{msg})

			continue
		}

		lane, ok := groups[group]
		if !ok {
			lane = len(lanes)
			groups[group] = lane
			lanes = append(lanes, nil)
		}

		lanes[lane] = append(lanes[lane], msg)
	}

	return lanes
}

func (c *sqsConsumer) handle(ctx context.Context, msg *types.Message) {
	// The handler's error has been reported by the time Deliver returns it, and
	// leaving the message on the queue is all there is to do about it.
	_ = c.deliverer.Deliver(ctx, toMessage(msg), func(ctx context.Context, handlerErr error) error { //nolint:errcheck // see above
		c.held.remove(msg)

		if handlerErr != nil {
			return nil //nolint:nilerr // settling did not fail, and Deliver reports the handler's error itself
		}

		_, err := c.receiver.DeleteMessage(ctx, &sqs.DeleteMessageInput{
			QueueUrl:      aws.String(c.queueURL),
			ReceiptHandle: msg.ReceiptHandle,
		})

		return errors.Wrap(err, "deleting SQS message")
	})
}

func toMessage(msg *types.Message) messagequeue.Message {
	attributes := make(map[string]string, len(msg.MessageAttributes))
	for name := range msg.MessageAttributes {
		value := msg.MessageAttributes[name]
		if value.StringValue != nil {
			attributes[name] = *value.StringValue
		} else {
			attributes[name] = string(value.BinaryValue)
		}
	}

	// Absent or malformed is zero, which is what an unknown attempt is.
	attempt, _ := strconv.Atoi(msg.Attributes[string(types.MessageSystemAttributeNameApproximateReceiveCount)]) //nolint:errcheck // see above

	return messagequeue.Message{
		ID:          aws.ToString(msg.MessageId),
		Body:        []byte(aws.ToString(msg.Body)),
		Attributes:  attributes,
		Attempt:     attempt,
		OrderingKey: msg.Attributes[string(types.MessageSystemAttributeNameMessageGroupId)],
	}
}

var _ messagequeue.ConsumerProvider = (*ConsumerProvider)(nil)

// ConsumerProvider is the Amazon SQS messagequeue.ConsumerProvider implementation. It is
// exported, and returned by NewSQSConsumerProvider, so a caller who has chosen
// Amazon SQS can depend on that choice rather than on the interface every
// broker shares.
type ConsumerProvider struct {
	o11y            observability.Observer
	tracerProvider  tracing.Provider
	metricsProvider metrics.Provider
	consumerCache   map[string]messagequeue.Consumer
	sqsClient       messageReceiver
	cfg             Config
	consumerCacheMu sync.RWMutex
}

// NewSQSConsumerProvider returns a ConsumerProvider for SQS.
func NewSQSConsumerProvider(ctx context.Context, queueCfg Config, opts ...Option) (*ConsumerProvider, error) {
	o := newOptions(opts)
	resolved := queueCfg.WithDefaults()

	if err := resolved.ValidateWithContext(ctx); err != nil {
		return nil, errors.Wrap(err, "validating SQS config")
	}

	var loadOpts []func(*config.LoadOptions) error
	if resolved.QueueAddress != "" {
		// Override the AWS endpoint (e.g. to point at localstack) when configured.
		loadOpts = append(loadOpts, config.WithBaseEndpoint(resolved.QueueAddress))
	}

	cfg, err := config.LoadDefaultConfig(ctx, loadOpts...)
	if err != nil {
		return nil, errors.Wrap(err, "loading default AWS config")
	}
	svc := sqs.NewFromConfig(cfg)

	return &ConsumerProvider{
		o11y:            observability.NewObserver("sqs_consumer_provider", o.logger, o.tracerProvider),
		tracerProvider:  o.tracerProvider,
		metricsProvider: o.metricsProvider,
		sqsClient:       svc,
		cfg:             resolved,
		consumerCache:   map[string]messagequeue.Consumer{},
	}, nil
}

// Close is a no-op: the SQS client is a stateless HTTP client with nothing to
// release.
func (p *ConsumerProvider) Close() {}

// Shutdown is Close under the name a do container calls.
func (p *ConsumerProvider) Shutdown(context.Context) error {
	p.Close()

	return nil
}

// NewConsumer returns a Consumer for the given topic (queue URL).
func (p *ConsumerProvider) NewConsumer(ctx context.Context, topic string, handler messagequeue.Handler, opts ...messagequeue.ConsumerOption) (messagequeue.Consumer, error) {
	_, op := p.o11y.Begin(ctx)
	defer op.End()

	if topic == "" {
		return nil, op.Error(messagequeue.ErrEmptyTopicName, "providing consumer")
	}

	op.Set(keys.TopicKey, topic)

	o, err := messagequeue.NewConsumerOptions(opts...)
	if err != nil {
		return nil, op.Error(err, "providing consumer")
	}

	p.consumerCacheMu.Lock()
	defer p.consumerCacheMu.Unlock()

	// Returning the cached consumer would hand this caller someone else's
	// handler, and their own would never see a message.
	if _, ok := p.consumerCache[topic]; ok {
		return nil, op.Error(
			errors.Wrapf(messagequeue.ErrConsumerAlreadyRegistered, "topic %q", topic),
			"providing consumer",
		)
	}

	var c *sqsConsumer

	c, err = provideSQSConsumer(op.Logger(), p.tracerProvider, p.metricsProvider, p.sqsClient, topic, p.cfg, handler, o, func() {
		topics.Evict[messagequeue.Consumer](&p.consumerCacheMu, p.consumerCache, topic, c)
	})
	if err != nil {
		return nil, op.Error(err, "providing consumer")
	}
	p.consumerCache[topic] = c

	return c, nil
}
