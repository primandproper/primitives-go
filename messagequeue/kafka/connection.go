package kafka

import (
	"context"
	"crypto/tls"
	"net"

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

	// dialFunc opens a connection to a broker.
	dialFunc func(ctx context.Context, network, address string) (net.Conn, error)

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

	dial := dialFunc(o.dial)
	if mechanism != nil {
		// TLS comes before SASL on the wire, so whatever does one does both.
		dial, tlsConfig = authenticatedDial(dial, tlsConfig, mechanism), nil
	}

	transport := &kafka.Transport{Dial: dial, TLS: tlsConfig}

	return &connection{
		dialer: &kafka.Dialer{
			Timeout:   kafka.DefaultDialer.Timeout,
			DualStack: kafka.DefaultDialer.DualStack,
			DialFunc:  dial,
			TLS:       tlsConfig,
		},
		transport: transport,
		close:     transport.CloseIdleConnections,
	}, nil
}

// authenticatedDial wraps dial, or a plain net.Dialer if it is nil, to return
// connections that are already encrypted, if tlsConfig is not nil, and
// authenticated.
//
// kafka-go can do both itself, but its Dialer and its Transport each run the SASL
// exchange with no deadline and without watching the context, so a broker that
// accepts connections and never answers would block them forever. A deadline set
// on the connection does not help, because kafka-go resets it on every request.
// Closing the connection when ctx is done does. kafka-go gives the ctx it dials
// with a timeout, so that bounds callers that have none of their own.
func authenticatedDial(dial dialFunc, tlsConfig *tls.Config, mechanism sasl.Mechanism) dialFunc {
	if dial == nil {
		dial = (&net.Dialer{}).DialContext
	}

	return func(ctx context.Context, network, address string) (net.Conn, error) {
		raw, err := dial(ctx, network, address)
		if err != nil {
			return nil, err
		}

		stop := context.AfterFunc(ctx, func() { _ = raw.Close() }) //nolint:errcheck // closing is what fails the exchange; there is nothing to do if it was closed already

		conn, err := authenticate(ctx, raw, network, address, tlsConfig, mechanism)

		if !stop() {
			// The connection was closed, whether or not that was in time to fail
			// the exchange.
			return nil, errors.Wrapf(ctx.Err(), "authenticating to %s", address)
		}

		if err != nil {
			_ = raw.Close() //nolint:errcheck // cleanup on an already-failed connection

			return nil, err
		}

		return conn, nil
	}
}

// authenticate runs the TLS handshake, if tlsConfig is not nil, and then the SASL
// exchange over raw. It leaves closing raw to the caller.
func authenticate(ctx context.Context, raw net.Conn, network, address string, tlsConfig *tls.Config, mechanism sasl.Mechanism) (net.Conn, error) {
	conn := raw

	if tlsConfig != nil {
		if tlsConfig.ServerName == "" {
			host, _, err := net.SplitHostPort(address)
			if err != nil {
				return nil, errors.Wrap(err, "finding the server name for TLS")
			}

			tlsConfig = tlsConfig.Clone()
			tlsConfig.ServerName = host
		}

		tlsConn := tls.Client(raw, tlsConfig)
		if err := tlsConn.HandshakeContext(ctx); err != nil {
			return nil, errors.Wrap(err, "TLS handshake")
		}

		conn = tlsConn
	}

	// kafka-go exports its SASL exchange only as part of dialing. The kafka.Conn
	// it returns holds nothing but the connection, so it is dropped.
	dialer := &kafka.Dialer{
		SASLMechanism: mechanism,
		DialFunc:      func(context.Context, string, string) (net.Conn, error) { return conn, nil },
	}

	if _, err := dialer.DialContext(ctx, network, address); err != nil {
		return nil, err
	}

	return conn, nil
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
