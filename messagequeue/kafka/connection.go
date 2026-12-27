package kafka

import (
	"context"

	"github.com/primandproper/primitives-go/v3/errors"

	"github.com/segmentio/kafka-go"
	"github.com/segmentio/kafka-go/sasl"
	"github.com/segmentio/kafka-go/sasl/plain"
	"github.com/segmentio/kafka-go/sasl/scram"
)

type (
	// SASLMechanism is a SASL mechanism of the caller's own; see
	// WithSASLMechanism. One value authenticates every connection, so it must be
	// safe for concurrent use.
	//
	// It has the shape of kafka-go's sasl.Mechanism, so that an implementation of
	// that can be adapted by returning what its Start returns. The context passed
	// to Start carries the broker's address as kafka-go's sasl.Metadata, which
	// its aws_msk_iam_v2 mechanism reads.
	SASLMechanism interface {
		// Name is the mechanism's name, as the broker knows it.
		Name() string
		// Start begins authenticating one connection. It returns the exchange and
		// the initial response to send, which is nil for a mechanism without one.
		Start(ctx context.Context) (exchange SASLExchange, initialResponse []byte, err error)
	}

	// SASLExchange authenticates one connection.
	SASLExchange interface {
		// Next answers the broker's challenge, and reports whether the connection
		// is now authenticated.
		Next(ctx context.Context, challenge []byte) (done bool, response []byte, err error)
	}

	// saslAdapter makes a SASLMechanism one of kafka-go's.
	saslAdapter struct {
		SASLMechanism
	}

	// connection is how a provider reaches the brokers. kafka-go's writer goes
	// through a transport, and its reader and Ping through a dialer.
	connection struct {
		dialer    *kafka.Dialer
		transport kafka.RoundTripper
		// close releases a transport this provider does not share.
		close func()
	}
)

// Start implements sasl.Mechanism.
func (a saslAdapter) Start(ctx context.Context) (sasl.StateMachine, []byte, error) {
	return a.SASLMechanism.Start(ctx)
}

// newConnection builds the connection cfg and o describe: kafka-go's own
// defaults when they ask for nothing.
func newConnection(cfg *Config, o *options) (*connection, error) {
	tlsConfig, err := cfg.TLS.Build()
	if err != nil {
		return nil, err
	}

	mechanism, err := newSASLMechanism(&cfg.SASL, o.saslMechanism)
	if err != nil {
		return nil, err
	}

	if tlsConfig == nil && mechanism == nil && o.dial == nil {
		return &connection{dialer: kafka.DefaultDialer, transport: kafka.DefaultTransport, close: func() {}}, nil
	}

	transport := &kafka.Transport{Dial: o.dial, TLS: tlsConfig, SASL: mechanism}

	return &connection{
		dialer: &kafka.Dialer{
			Timeout:       kafka.DefaultDialer.Timeout,
			DualStack:     kafka.DefaultDialer.DualStack,
			DialFunc:      o.dial,
			TLS:           tlsConfig,
			SASLMechanism: mechanism,
		},
		transport: transport,
		close:     transport.CloseIdleConnections,
	}, nil
}

// newSASLMechanism returns custom if there is one, the mechanism cfg names
// otherwise, and nil for no authentication.
func newSASLMechanism(cfg *SASLConfig, custom SASLMechanism) (sasl.Mechanism, error) {
	if custom != nil {
		return saslAdapter{custom}, nil
	}

	if err := cfg.check(); err != nil {
		return nil, errors.Wrap(err, "validating SASL config")
	}

	algorithm := scram.SHA512

	switch cfg.Mechanism {
	case "":
		return nil, nil //nolint:nilnil // a nil mechanism is how kafka-go spells "no authentication"
	case SASLMechanismPlain:
		return plain.Mechanism{Username: cfg.Username, Password: cfg.Password.Reveal()}, nil
	case SASLMechanismSCRAMSHA256:
		algorithm = scram.SHA256
	}

	mechanism, err := scram.Mechanism(algorithm, cfg.Username, cfg.Password.Reveal())
	if err != nil {
		// Not wrapped: what the SCRAM library refuses is a character of the
		// credentials, and its error quotes them.
		return nil, errors.New("the SASL username or password holds a character SCRAM does not allow")
	}

	return mechanism, nil
}
