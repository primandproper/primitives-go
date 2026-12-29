// Package messagequeuecfg selects and builds messagequeue publisher and consumer
// providers from configuration, over Redis, SQS, GCP Pub/Sub, Kafka, or noop.
//
// The publishing and the consuming halves are configured independently — Config
// holds a MessageQueueConfig for each, with its own provider and credentials —
// so a service that reads from Kafka and writes to SQS is expressible, and so a
// process that only publishes never has to name a consumer it will not build.
package messagequeuecfg

import (
	"context"
	"slices"

	"github.com/primandproper/primitives-go/v3/config/cfgnorm"
	"github.com/primandproper/primitives-go/v3/errors"
	"github.com/primandproper/primitives-go/v3/messagequeue"
	"github.com/primandproper/primitives-go/v3/messagequeue/kafka"
	"github.com/primandproper/primitives-go/v3/messagequeue/noop"
	"github.com/primandproper/primitives-go/v3/messagequeue/pubsub"
	"github.com/primandproper/primitives-go/v3/messagequeue/redis"
	"github.com/primandproper/primitives-go/v3/messagequeue/sqs"

	validation "github.com/go-ozzo/ozzo-validation/v4"
)

const (
	// ProviderRedis is used to refer to redis.
	ProviderRedis provider = "redis"
	// ProviderSQS is used to refer to sqs.
	ProviderSQS provider = "sqs"
	// ProviderPubSub is used to refer to GCP Pub/Sub.
	ProviderPubSub provider = "pubsub"
	// ProviderKafka is used to refer to Kafka.
	ProviderKafka provider = "kafka"
	// ProviderNoop discards published messages and consumes nothing. It must be
	// selected deliberately — it is never what an unrecognized provider falls
	// back to.
	ProviderNoop provider = "noop"
)

// providers are every provider this package implements. Validation and both
// factories read it.
var providers = []string{
	string(ProviderRedis),
	string(ProviderSQS),
	string(ProviderPubSub),
	string(ProviderKafka),
	string(ProviderNoop),
}

var (
	ErrNilConfig = errors.New("nil message queue config provided")
)

type (
	// provider is used to indicate what messaging provider we'll use.
	provider string

	// MessageQueueConfig is used to indicate how the messaging provider should be configured.
	MessageQueueConfig struct {
		_        struct{}      `json:"-"            yaml:"-"`
		Provider provider      `env:"PROVIDER"      json:"provider,omitempty" yaml:"provider,omitempty"`
		PubSub   pubsub.Config `envPrefix:"PUBSUB_" json:"pubSub,omitzero"    yaml:"pubSub,omitempty"`
		Redis    redis.Config  `envPrefix:"REDIS_"  json:"redis,omitzero"     yaml:"redis,omitempty"`
		Kafka    kafka.Config  `envPrefix:"KAFKA_"  json:"kafka,omitzero"     yaml:"kafka,omitempty"`
		SQS      sqs.Config    `envPrefix:"SQS_"    json:"sqs,omitzero"       yaml:"sqs,omitempty"`
	}

	// Config is used to indicate how the messaging provider should be configured.
	Config struct {
		_ struct{} `json:"-" yaml:"-"`

		Consumer  MessageQueueConfig `envPrefix:"CONSUMER_"  json:"consumer,omitzero"  yaml:"consumer,omitempty"`
		Publisher MessageQueueConfig `envPrefix:"PUBLISHER_" json:"publisher,omitzero" yaml:"publisher,omitempty"`
	}
)

var (
	_ validation.ValidatableWithContext = (*Config)(nil)
	_ validation.ValidatableWithContext = (*MessageQueueConfig)(nil)
)

// WithDefaults returns a copy of c with the SQS block's defaults applied. The
// other providers' blocks have none.
func (c MessageQueueConfig) WithDefaults() MessageQueueConfig {
	c.SQS = c.SQS.WithDefaults()

	return c
}

// WithDefaults returns a copy of c with both halves' defaults applied.
func (c Config) WithDefaults() Config {
	c.Consumer = c.Consumer.WithDefaults()
	c.Publisher = c.Publisher.WithDefaults()

	return c
}

// ValidateWithContext validates a MessageQueueConfig struct.
//
// The selected provider's own block is validated and the others are skipped.
// Naming the provider used to be the whole of it, which left every leaf
// provider's rules unreachable: a redis queue with no addresses, a kafka one
// with no brokers and a pubsub one with no project all validated clean and
// then failed — or, for redis, did not fail, and returned a provider holding a
// nil client.
//
// The sub-configs here are values rather than pointers, and each is validated
// through an explicit validation.By rather than left to ozzo. ValidateStruct
// dereferences the field pointer it is handed before looking for a Validatable,
// so `validation.Field(&c.Kafka)` offers ozzo a kafka.Config value — and every
// ValidateWithContext in this module has a pointer receiver, which a value does
// not satisfy. Naming the field was therefore indistinguishable from not naming
// it. The pointer sub-configs elsewhere in this module do not have the problem,
// because dereferencing a **Config leaves a *Config.
func (c *MessageQueueConfig) ValidateWithContext(ctx context.Context) error {
	resolved := c.WithDefaults()
	provider := cfgnorm.Provider(string(resolved.Provider))

	// selected returns a rule that validates sub, for the one provider that
	// names it, and does nothing for the rest.
	selected := func(name string, sub validation.ValidatableWithContext) validation.Rule {
		return validation.By(func(any) error {
			if provider != name {
				return nil
			}

			return sub.ValidateWithContext(ctx)
		})
	}

	return validation.ValidateStructWithContext(ctx, &resolved,
		validation.Field(&resolved.Provider, validation.Required, validation.By(func(any) error {
			// Checked normalized, matching dispatch: validating the raw string
			// rejected "Redis" and " kafka " while the factories built them.
			if !slices.Contains(providers, provider) {
				return errors.Wrapf(errors.ErrUnknownProvider, "messagequeue provider %q", resolved.Provider)
			}

			return nil
		})),
		validation.Field(&resolved.Redis, selected(string(ProviderRedis), &resolved.Redis)),
		validation.Field(&resolved.SQS, selected(string(ProviderSQS), &resolved.SQS)),
		validation.Field(&resolved.PubSub, selected(string(ProviderPubSub), &resolved.PubSub)),
		validation.Field(&resolved.Kafka, selected(string(ProviderKafka), &resolved.Kafka)),
	)
}

// ValidateWithContext validates a Config struct.
//
// Both halves are invoked explicitly, for the reason MessageQueueConfig's own
// validation gives: naming a struct-valued field to ozzo is indistinguishable
// from not naming it, because it dereferences the field pointer before looking
// for the pointer-receiver Validatable. A zero Config validated clean.
func (c *Config) ValidateWithContext(ctx context.Context) error {
	resolved := c.WithDefaults()

	return validation.ValidateStructWithContext(ctx, &resolved,
		validation.Field(&resolved.Consumer, validation.By(func(any) error { return resolved.Consumer.ValidateWithContext(ctx) })),
		validation.Field(&resolved.Publisher, validation.By(func(any) error { return resolved.Publisher.ValidateWithContext(ctx) })),
	)
}

// NewConsumerProvider provides a ConsumerProvider.
//
// Each provider is built into a variable and returned only once its error is
// known to be nil. The provider constructors return their own concrete types,
// so returning one straight through would convert a nil *redis.ConsumerProvider into a
// non-nil messagequeue.ConsumerProvider on the error path, and a caller testing the
// result against nil would find a value that panics on first use.
func NewConsumerProvider(ctx context.Context, c *Config, opts ...Option) (messagequeue.ConsumerProvider, error) {
	o := newOptions(opts)
	logger, tracerProvider, metricsProvider := o.logger, o.tracerProvider, o.metricsProvider

	if c == nil {
		return nil, ErrNilConfig
	}

	resolved := c.WithDefaults()

	provider, err := cfgnorm.SelectProvider(string(resolved.Consumer.Provider), providers, "messagequeue consumer provider")
	if err != nil {
		return nil, err
	}

	if err = resolved.Consumer.ValidateWithContext(ctx); err != nil {
		return nil, errors.Wrap(err, "validating messagequeue consumer config")
	}

	switch provider {
	case string(ProviderRedis):
		p, provErr := redis.NewRedisConsumerProvider(ctx, resolved.Consumer.Redis, redis.WithLogger(logger), redis.WithTracerProvider(tracerProvider), redis.WithMetricsProvider(metricsProvider))
		if provErr != nil {
			return nil, provErr
		}

		return p, nil
	case string(ProviderSQS):
		p, provErr := sqs.NewSQSConsumerProvider(ctx, resolved.Consumer.SQS, sqs.WithLogger(logger), sqs.WithTracerProvider(tracerProvider), sqs.WithMetricsProvider(metricsProvider))
		if provErr != nil {
			return nil, provErr
		}

		return p, nil
	case string(ProviderKafka):
		return kafka.NewKafkaConsumerProvider(resolved.Consumer.Kafka, kafka.WithLogger(logger), kafka.WithTracerProvider(tracerProvider), kafka.WithMetricsProvider(metricsProvider)), nil
	case string(ProviderPubSub):
		p, provErr := pubsub.NewPubSubConsumerProvider(ctx, resolved.Consumer.PubSub, pubsub.WithLogger(logger), pubsub.WithTracerProvider(tracerProvider), pubsub.WithMetricsProvider(metricsProvider))
		if provErr != nil {
			return nil, provErr
		}

		return p, nil
	case string(ProviderNoop):
		return noop.NewConsumerProvider(), nil
	default:
		return nil, errors.Wrapf(errors.ErrUnknownProvider, "messagequeue consumer provider %q", resolved.Consumer.Provider)
	}
}

// NewPublisherProvider provides a PublisherProvider.
//
// Each provider is built into a variable and returned only once its error is
// known to be nil. The provider constructors return their own concrete types,
// so returning one straight through would convert a nil *redis.PublisherProvider into a
// non-nil messagequeue.PublisherProvider on the error path, and a caller testing the
// result against nil would find a value that panics on first use.
func NewPublisherProvider(ctx context.Context, c *Config, opts ...Option) (messagequeue.PublisherProvider, error) {
	o := newOptions(opts)
	logger, tracerProvider, metricsProvider := o.logger, o.tracerProvider, o.metricsProvider

	if c == nil {
		return nil, ErrNilConfig
	}

	resolved := c.WithDefaults()

	provider, err := cfgnorm.SelectProvider(string(resolved.Publisher.Provider), providers, "messagequeue publisher provider")
	if err != nil {
		return nil, err
	}

	if err = resolved.Publisher.ValidateWithContext(ctx); err != nil {
		return nil, errors.Wrap(err, "validating messagequeue publisher config")
	}

	switch provider {
	case string(ProviderRedis):
		p, provErr := redis.NewRedisPublisherProvider(ctx, resolved.Publisher.Redis, redis.WithLogger(logger), redis.WithTracerProvider(tracerProvider), redis.WithMetricsProvider(metricsProvider))
		if provErr != nil {
			return nil, provErr
		}

		return p, nil
	case string(ProviderSQS):
		p, provErr := sqs.NewSQSPublisherProvider(ctx, resolved.Publisher.SQS, sqs.WithLogger(logger), sqs.WithTracerProvider(tracerProvider), sqs.WithMetricsProvider(metricsProvider))
		if provErr != nil {
			return nil, provErr
		}

		return p, nil
	case string(ProviderKafka):
		return kafka.NewKafkaPublisherProvider(resolved.Publisher.Kafka, kafka.WithLogger(logger), kafka.WithTracerProvider(tracerProvider), kafka.WithMetricsProvider(metricsProvider)), nil
	case string(ProviderPubSub):
		p, provErr := pubsub.NewPubSubPublisherProvider(ctx, resolved.Publisher.PubSub, pubsub.WithLogger(logger), pubsub.WithTracerProvider(tracerProvider), pubsub.WithMetricsProvider(metricsProvider))
		if provErr != nil {
			return nil, provErr
		}

		return p, nil
	case string(ProviderNoop):
		return noop.NewPublisherProvider(), nil
	default:
		return nil, errors.Wrapf(errors.ErrUnknownProvider, "messagequeue publisher provider %q", resolved.Publisher.Provider)
	}
}
