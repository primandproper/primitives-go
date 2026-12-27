package kafka

import (
	"context"
	"crypto/tls"
	"errors"
	"io"
	"net"
	"path/filepath"
	"testing"
	"time"

	"github.com/primandproper/primitives-go/v3/config"
	"github.com/primandproper/primitives-go/v3/internal/testcerts"
	"github.com/primandproper/primitives-go/v3/messagequeue"

	"github.com/segmentio/kafka-go"
	"github.com/segmentio/kafka-go/protocol"
	"github.com/segmentio/kafka-go/protocol/apiversions"
	"github.com/segmentio/kafka-go/protocol/saslauthenticate"
	"github.com/segmentio/kafka-go/protocol/saslhandshake"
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

// fakeBroker answers a client up to the end of its SASL exchange, and reports
// what the client sent.
type fakeBroker struct {
	serverNames chan string
	mechanisms  chan string
	responses   chan string
	address     string
	// handshakeError is the error code it answers a SASL handshake with.
	handshakeError int16
}

// newFakeBroker starts a fakeBroker, which takes TLS if certs is not nil.
func newFakeBroker(t *testing.T, certs *testcerts.Bundle, handshakeError int16) *fakeBroker {
	t.Helper()

	broker := &fakeBroker{
		serverNames:    make(chan string, 16),
		mechanisms:     make(chan string, 16),
		responses:      make(chan string, 16),
		handshakeError: handshakeError,
	}

	broker.address = listen(t, certs, broker.serverNames, broker.serve)

	return broker
}

func (b *fakeBroker) serve(conn net.Conn) {
	for {
		version, id, _, request, err := protocol.ReadRequest(conn)
		if err != nil {
			return
		}

		var response protocol.Message

		switch r := request.(type) {
		case *apiversions.Request:
			response = &apiversions.Response{ApiKeys: []apiversions.ApiKeyResponse{
				{ApiKey: int16(protocol.ApiVersions), MaxVersion: 2},
				{ApiKey: int16(protocol.SaslHandshake), MaxVersion: 1},
				{ApiKey: int16(protocol.SaslAuthenticate), MaxVersion: 1},
			}}
		case *saslhandshake.Request:
			b.mechanisms <- r.Mechanism
			response = &saslhandshake.Response{ErrorCode: b.handshakeError}
		case *saslauthenticate.Request:
			b.responses <- string(r.AuthBytes)
			response = &saslauthenticate.Response{}
		default:
			return
		}

		if err = protocol.WriteResponse(conn, version, id, response); err != nil {
			return
		}
	}
}

// listen hands every connection to a loopback port to serve, and closes it when
// serve returns. With certs it takes TLS, and reports the server names asked for.
func listen(t *testing.T, certs *testcerts.Bundle, serverNames chan<- string, serve func(net.Conn)) string {
	t.Helper()

	listener, err := (&net.ListenConfig{}).Listen(t.Context(), "tcp", "127.0.0.1:0")
	must.NoError(t, err)

	if certs != nil {
		certificate, certErr := tls.X509KeyPair(certs.Certificate, certs.Key)
		must.NoError(t, certErr)

		listener = tls.NewListener(listener, &tls.Config{
			GetCertificate: func(hello *tls.ClientHelloInfo) (*tls.Certificate, error) {
				select {
				case serverNames <- hello.ServerName:
				default:
				}

				return &certificate, nil
			},
		})
	}

	t.Cleanup(func() { _ = listener.Close() })

	go func() {
		for {
			conn, acceptErr := listener.Accept()
			if acceptErr != nil {
				return
			}

			go func() {
				defer func() { _ = conn.Close() }()

				serve(conn)
			}()
		}
	}()

	return listener.Addr().String()
}

// returnsWithin fails t if f takes longer than limit.
func returnsWithin(t *testing.T, limit time.Duration, f func() error) error {
	t.Helper()

	done := make(chan error, 1)
	go func() { done <- f() }()

	select {
	case err := <-done:
		return err
	case <-time.After(limit):
		t.Fatalf("still blocked after %s", limit)

		return nil
	}
}

// TestStalledBroker is about a broker that accepts connections and never answers.
func TestStalledBroker(T *testing.T) {
	T.Parallel()

	const (
		patience = 500 * time.Millisecond
		limit    = 20 * time.Second
	)

	certs := testcerts.New(T)

	for name, server := range map[string]*testcerts.Bundle{"plaintext": nil, "TLS": certs} {
		// stalled starts such a broker. It reports each connection the client
		// hangs up on.
		stalled := func(t *testing.T) (cfg Config, hungUp <-chan struct{}) {
			t.Helper()

			closed := make(chan struct{}, 16)
			address := listen(t, server, nil, func(conn net.Conn) {
				_, _ = io.Copy(io.Discard, conn)
				closed <- struct{}{}
			})

			cfg = Config{
				Brokers: []string{address},
				GroupID: "group",
				SASL:    SASLConfig{Mechanism: SASLMechanismPlain, Username: "u", Password: "p"},
			}
			if server != nil {
				cfg.TLS = config.ClientTLS{Enabled: true, CAFile: server.CAFile}
			}

			return cfg, closed
		}

		T.Run("Ping stops with its context, "+name, func(t *testing.T) {
			t.Parallel()

			cfg, hungUp := stalled(t)
			provider := NewKafkaPublisherProvider(cfg)
			t.Cleanup(provider.Close)

			ctx, cancel := context.WithTimeout(t.Context(), patience)
			defer cancel()

			err := returnsWithin(t, limit, func() error { return provider.Ping(ctx) })
			test.ErrorIs(t, err, context.DeadlineExceeded)

			_ = returnsWithin(t, limit, func() error { <-hungUp; return nil })
		})

		T.Run("the publisher's transport hangs up, "+name, func(t *testing.T) {
			t.Parallel()

			cfg, hungUp := stalled(t)
			conn, err := newConnection(&cfg, newOptions(nil))
			must.NoError(t, err)
			t.Cleanup(conn.close)

			transport, ok := conn.transport.(*kafka.Transport)
			must.True(t, ok)
			transport.DialTimeout = patience

			err = returnsWithin(t, limit, func() error {
				_, tripErr := transport.RoundTrip(t.Context(), kafka.TCP(cfg.Brokers...), &apiversions.Request{})

				return tripErr
			})
			test.ErrorIs(t, err, context.DeadlineExceeded)

			_ = returnsWithin(t, limit, func() error { <-hungUp; return nil })
		})

		T.Run("a consumer closes, "+name, func(t *testing.T) {
			t.Parallel()

			cfg, _ := stalled(t)
			provider := NewKafkaConsumerProvider(cfg)
			must.NoError(t, provider.connectionErr)
			provider.dialer.Timeout = patience

			consumer, err := provider.NewConsumer(t.Context(), "topic", func(context.Context, messagequeue.Message) error { return nil })
			must.NoError(t, err)

			_ = returnsWithin(t, limit, func() error { return consumer.Close(t.Context()) })
		})
	}
}

func TestAuthenticatedDial(T *testing.T) {
	T.Parallel()

	T.Run("the connection outlives the context it was dialed with", func(t *testing.T) {
		t.Parallel()

		broker := newFakeBroker(t, nil, 0)
		ctx, cancel := context.WithCancel(t.Context())
		defer cancel()

		conn, err := authenticatedDial(nil, nil, saslAdapter{fakeMechanism{}})(ctx, "tcp", broker.address)
		must.NoError(t, err)
		t.Cleanup(func() { _ = conn.Close() })

		cancel()

		versions, err := kafka.NewConn(conn, "", 0).ApiVersions()
		must.NoError(t, err)
		test.SliceLen(t, 3, versions)
	})

	T.Run("fails on an address TLS cannot take a server name from", func(t *testing.T) {
		t.Parallel()

		client, server := net.Pipe()
		t.Cleanup(func() { _ = server.Close() })

		dial := func(context.Context, string, string) (net.Conn, error) { return client, nil }
		_, err := authenticatedDial(dial, &tls.Config{}, saslAdapter{fakeMechanism{}})(t.Context(), "tcp", "broker")
		test.ErrorContains(t, err, "server name")

		// It closed the connection it was given.
		_, err = client.Write([]byte("x"))
		test.ErrorIs(t, err, io.ErrClosedPipe)
	})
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

	T.Run("gives the dialer and the transport the same TLS settings", func(t *testing.T) {
		t.Parallel()

		conn, err := newConnection(&Config{
			TLS: config.ClientTLS{Enabled: true, CAFile: testcerts.New(t).CAFile, ServerName: "broker"},
		}, newOptions(nil))
		must.NoError(t, err)

		transport, ok := conn.transport.(*kafka.Transport)
		must.True(t, ok)

		must.NotNil(t, conn.dialer.TLS)
		must.NotNil(t, transport.TLS)
		test.EqOp(t, "broker", conn.dialer.TLS.ServerName)
		test.EqOp(t, "broker", transport.TLS.ServerName)
	})

	for _, mechanism := range []string{SASLMechanismPlain, SASLMechanismSCRAMSHA256, SASLMechanismSCRAMSHA512} {
		T.Run("Ping and Publish use the same TLS and SASL settings, "+mechanism, func(t *testing.T) {
			t.Parallel()

			certs := testcerts.New(t)
			broker := newFakeBroker(t, certs, int16(kafka.UnsupportedSASLMechanism))
			provider := NewKafkaPublisherProvider(Config{
				Brokers: []string{broker.address},
				TLS:     config.ClientTLS{Enabled: true, CAFile: certs.CAFile, ServerName: "localhost"},
				SASL:    SASLConfig{Mechanism: mechanism, Username: "u", Password: "p"},
			})
			t.Cleanup(provider.Close)

			publisher, err := provider.NewPublisher(t.Context(), "topic")
			must.NoError(t, err)

			for _, connect := range []func() error{
				func() error { return provider.Ping(t.Context()) },
				func() error { return publisher.Publish(t.Context(), "x") },
			} {
				must.ErrorIs(t, connect(), kafka.UnsupportedSASLMechanism)
				test.EqOp(t, "localhost", <-broker.serverNames)
				test.EqOp(t, mechanism, <-broker.mechanisms)
			}
		})
	}

	T.Run("authenticates over TLS, naming the broker it dialed", func(t *testing.T) {
		t.Parallel()

		certs := testcerts.New(t)
		broker := newFakeBroker(t, certs, 0)
		provider := NewKafkaPublisherProvider(Config{
			Brokers: []string{broker.address},
			TLS:     config.ClientTLS{Enabled: true, CAFile: certs.CAFile},
			SASL:    SASLConfig{Mechanism: SASLMechanismPlain, Username: "u", Password: "p"},
		})
		t.Cleanup(provider.Close)

		must.NoError(t, provider.Ping(t.Context()))
		test.EqOp(t, "\x00u\x00p", <-broker.responses)
	})

	T.Run("a caller's mechanism replaces the configured one", func(t *testing.T) {
		t.Parallel()

		broker := newFakeBroker(t, nil, 0)
		provider := NewKafkaPublisherProvider(Config{
			Brokers: []string{broker.address},
			SASL:    SASLConfig{Mechanism: SASLMechanismPlain, Username: "u", Password: "p"},
		}, WithSASLMechanism(fakeMechanism{}))
		t.Cleanup(provider.Close)

		must.NoError(t, provider.Ping(t.Context()))
		test.EqOp(t, "FAKE", <-broker.mechanisms)
		// The mechanism answers with the host it was told it is talking to.
		test.EqOp(t, "127.0.0.1", <-broker.responses)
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
