package kafka

import (
	"context"
	"errors"
	"net"
	"path/filepath"
	"testing"

	"github.com/primandproper/primitives-go/v3/config"
	"github.com/primandproper/primitives-go/v3/internal/testcerts"

	"github.com/segmentio/kafka-go"
	"github.com/segmentio/kafka-go/sasl"
	"github.com/shoenig/test"
	"github.com/shoenig/test/must"
)

// fakeMechanism is a SASLMechanism that authenticates in one step.
type fakeMechanism struct{}

func (fakeMechanism) Name() string { return "FAKE" }

func (fakeMechanism) Start(ctx context.Context) (exchange SASLExchange, initialResponse []byte, err error) {
	return fakeMechanism{}, []byte(sasl.MetadataFromContext(ctx).Host), nil
}

func (fakeMechanism) Next(context.Context, []byte) (done bool, response []byte, err error) {
	return true, nil, nil
}

func TestNewConnection(T *testing.T) {
	T.Parallel()

	T.Run("is kafka-go's own when nothing is configured", func(t *testing.T) {
		t.Parallel()

		conn, err := newConnection(&Config{}, newOptions(nil))
		must.NoError(t, err)
		test.True(t, conn.dialer == kafka.DefaultDialer)
		test.True(t, conn.transport == kafka.DefaultTransport)
	})

	T.Run("gives the dialer and the transport the same settings", func(t *testing.T) {
		t.Parallel()

		for _, mechanism := range []string{SASLMechanismPlain, SASLMechanismSCRAMSHA256, SASLMechanismSCRAMSHA512} {
			conn, err := newConnection(&Config{
				TLS:  config.ClientTLS{Enabled: true, CAFile: testcerts.New(t).CAFile, ServerName: "broker"},
				SASL: SASLConfig{Mechanism: mechanism, Username: "u", Password: "p"},
			}, newOptions(nil))
			must.NoError(t, err)

			transport, ok := conn.transport.(*kafka.Transport)
			must.True(t, ok)

			must.NotNil(t, conn.dialer.TLS)
			must.NotNil(t, transport.TLS)

			test.EqOp(t, "broker", conn.dialer.TLS.ServerName)
			test.EqOp(t, "broker", transport.TLS.ServerName)
			test.EqOp(t, mechanism, conn.dialer.SASLMechanism.Name())
			test.EqOp(t, mechanism, transport.SASL.Name())
		}
	})

	T.Run("a caller's mechanism replaces the configured one", func(t *testing.T) {
		t.Parallel()

		conn, err := newConnection(
			&Config{SASL: SASLConfig{Mechanism: SASLMechanismPlain, Username: "u", Password: "p"}},
			newOptions([]Option{WithSASLMechanism(fakeMechanism{})}),
		)
		must.NoError(t, err)
		test.EqOp(t, "FAKE", conn.dialer.SASLMechanism.Name())

		ctx := sasl.WithMetadata(t.Context(), &sasl.Metadata{Host: "broker"})
		exchange, initial, err := conn.dialer.SASLMechanism.Start(ctx)
		must.NoError(t, err)
		test.EqOp(t, "broker", string(initial))

		done, _, err := exchange.Next(ctx, nil)
		must.NoError(t, err)
		test.True(t, done)
	})

	T.Run("does not repeat credentials SCRAM refuses", func(t *testing.T) {
		t.Parallel()

		_, err := newConnection(&Config{SASL: SASLConfig{
			Mechanism: SASLMechanismSCRAMSHA512,
			Username:  "user",
			Password:  "hunter2\x00",
		}}, newOptions(nil))
		must.Error(t, err)
		test.StrNotContains(t, err.Error(), "hunter2")
	})
}

func TestProviders_UnusableConnection(T *testing.T) {
	T.Parallel()

	for name, cfg := range map[string]Config{
		"absent CA file":        {TLS: config.ClientTLS{Enabled: true, CAFile: filepath.Join(T.TempDir(), "absent")}},
		"TLS that is not on":    {TLS: config.ClientTLS{ServerName: "broker"}},
		"SASL with no password": {SASL: SASLConfig{Mechanism: SASLMechanismPlain, Username: "u"}},
	} {
		cfg.Brokers, cfg.GroupID = []string{"localhost:9092"}, "group"

		T.Run(name, func(t *testing.T) {
			t.Parallel()

			publishers := NewKafkaPublisherProvider(cfg)
			t.Cleanup(publishers.Close)

			_, err := publishers.NewPublisher(t.Context(), "topic")
			test.ErrorContains(t, err, "configuring kafka connection")
			test.ErrorContains(t, publishers.Ping(t.Context()), "configuring kafka connection")

			_, err = NewKafkaConsumerProvider(cfg).NewConsumer(t.Context(), "topic", nil)
			test.ErrorContains(t, err, "configuring kafka connection")
		})
	}
}

func TestWithDialer(T *testing.T) {
	T.Parallel()

	refused := errors.New("refused")
	provider := NewKafkaPublisherProvider(Config{Brokers: []string{"broker:9092"}}, WithDialer(
		func(_ context.Context, _, address string) (net.Conn, error) {
			test.EqOp(T, "broker:9092", address)

			return nil, refused
		},
	))
	T.Cleanup(provider.Close)

	T.Run("Ping goes through it", func(t *testing.T) {
		t.Parallel()

		test.ErrorIs(t, provider.Ping(t.Context()), refused)
	})

	T.Run("publishing goes through it", func(t *testing.T) {
		t.Parallel()

		publisher, err := provider.NewPublisher(t.Context(), "topic")
		must.NoError(t, err)
		test.ErrorIs(t, publisher.Publish(t.Context(), "x"), refused)
	})
}
