package kafka

import (
	"bytes"
	"context"
	"crypto/pbkdf2"
	"crypto/sha256"
	"crypto/sha512"
	"fmt"
	"net"
	"slices"
	"sync"
	"testing"
	"time"

	"github.com/primandproper/primitives-go/v3/config"
	"github.com/primandproper/primitives-go/v3/identifiers"
	"github.com/primandproper/primitives-go/v3/internal/testcerts"
	"github.com/primandproper/primitives-go/v3/messagequeue"
	"github.com/primandproper/primitives-go/v3/observability/logging"
	"github.com/primandproper/primitives-go/v3/observability/logging/slog"
	"github.com/primandproper/primitives-go/v3/testutils/containers"

	"github.com/segmentio/kafka-go"
	"github.com/shoenig/test"
	"github.com/shoenig/test/must"
	testwait "github.com/shoenig/test/wait"
	"github.com/testcontainers/testcontainers-go"
	"github.com/testcontainers/testcontainers-go/wait"
	sdktrace "go.opentelemetry.io/otel/sdk/trace"
	"go.opentelemetry.io/otel/sdk/trace/tracetest"
)

const (
	scramIterations = 4096

	// securedKafkaImage is the JVM build of kafkaImage. The native one fails every
	// SASL handshake: it was compiled without the methods the broker calls.
	securedKafkaImage = "apache/kafka:4.0.0"

	saslUsername = "service"
	saslPassword = "correct-horse-battery-staple"
)

type securedKafka struct {
	testcontainers.Container

	// admin is a plaintext listener, for setting the broker up.
	admin string
	// secured takes SCRAM over TLS and nothing else.
	secured string
}

// freeAddresses returns two loopback addresses nothing is listening on.
func freeAddresses(ctx context.Context) (first, second string, err error) {
	one, err := (&net.ListenConfig{}).Listen(ctx, "tcp", "127.0.0.1:0")
	if err != nil {
		return "", "", err
	}
	// Held until both are chosen, so that they differ.
	defer func() { _ = one.Close() }()

	two, err := (&net.ListenConfig{}).Listen(ctx, "tcp", "127.0.0.1:0")
	if err != nil {
		return "", "", err
	}
	defer func() { _ = two.Close() }()

	return one.Addr().String(), two.Addr().String(), nil
}

// startSecuredKafka runs a single-node broker that takes clients over SASL_SSL.
// See startKafka about the ports.
func startSecuredKafka(ctx context.Context, certs *testcerts.Bundle) (*securedKafka, error) {
	admin, secured, err := freeAddresses(ctx)
	if err != nil {
		return nil, err
	}

	c, err := testcontainers.GenericContainer(ctx, testcontainers.GenericContainerRequest{
		Started:      true,
		Image:        securedKafkaImage,
		ExposedPorts: []string{admin + ":9092/tcp", secured + ":9094/tcp"},
		Files: []testcontainers.ContainerFile{{
			Reader:            bytes.NewReader(slices.Concat(certs.Key, certs.Certificate)),
			ContainerFilePath: "/tmp/server.pem",
			FileMode:          0o644,
		}},
		Env: map[string]string{
			"KAFKA_NODE_ID":                                  "1",
			"KAFKA_PROCESS_ROLES":                            "broker,controller",
			"KAFKA_LISTENERS":                                "PLAINTEXT://:9092,CLIENT://:9094,CONTROLLER://:9093",
			"KAFKA_ADVERTISED_LISTENERS":                     "PLAINTEXT://" + admin + ",CLIENT://" + secured,
			"KAFKA_LISTENER_SECURITY_PROTOCOL_MAP":           "PLAINTEXT:PLAINTEXT,CLIENT:SASL_SSL,CONTROLLER:PLAINTEXT",
			"KAFKA_CONTROLLER_LISTENER_NAMES":                "CONTROLLER",
			"KAFKA_CONTROLLER_QUORUM_VOTERS":                 "1@localhost:9093",
			"KAFKA_OFFSETS_TOPIC_REPLICATION_FACTOR":         "1",
			"KAFKA_TRANSACTION_STATE_LOG_REPLICATION_FACTOR": "1",
			"KAFKA_TRANSACTION_STATE_LOG_MIN_ISR":            "1",
			"KAFKA_GROUP_INITIAL_REBALANCE_DELAY_MS":         "0",
			"KAFKA_SASL_ENABLED_MECHANISMS":                  "SCRAM-SHA-256,SCRAM-SHA-512",
			"KAFKA_SSL_KEYSTORE_TYPE":                        "PEM",
			"KAFKA_SSL_KEYSTORE_LOCATION":                    "/tmp/server.pem",
			// The image spells "-" as "___".
			"KAFKA_LISTENER_NAME_CLIENT_SCRAM___SHA___256_SASL_JAAS_CONFIG": "org.apache.kafka.common.security.scram.ScramLoginModule required;",
			"KAFKA_LISTENER_NAME_CLIENT_SCRAM___SHA___512_SASL_JAAS_CONFIG": "org.apache.kafka.common.security.scram.ScramLoginModule required;",
		},
		WaitingFor: wait.ForLog("Kafka Server started"),
	})
	if err != nil {
		return nil, err
	}

	return &securedKafka{Container: c, admin: admin, secured: secured}, nil
}

// createUser gives saslUsername its password for both SCRAM mechanisms.
func (k *securedKafka) createUser(ctx context.Context) error {
	salt := []byte("a salt for the tests")

	sha256Password, err := pbkdf2.Key(sha256.New, saslPassword, salt, scramIterations, sha256.Size)
	if err != nil {
		return err
	}

	sha512Password, err := pbkdf2.Key(sha512.New, saslPassword, salt, scramIterations, sha512.Size)
	if err != nil {
		return err
	}

	client := &kafka.Client{Addr: kafka.TCP(k.admin)}

	// One request may name a user only once.
	for mechanism, salted := range map[kafka.ScramMechanism][]byte{
		kafka.ScramMechanismSha256: sha256Password,
		kafka.ScramMechanismSha512: sha512Password,
	} {
		response, alterErr := client.AlterUserScramCredentials(ctx, &kafka.AlterUserScramCredentialsRequest{
			Upsertions: []kafka.UserScramCredentialsUpsertion{{
				Name:           saslUsername,
				Mechanism:      mechanism,
				Iterations:     scramIterations,
				Salt:           salt,
				SaltedPassword: salted,
			}},
		})
		if alterErr != nil {
			return alterErr
		}

		for i := range response.Results {
			if resultErr := response.Results[i].Error; resultErr != nil {
				return resultErr
			}
		}
	}

	return nil
}

// syncBuffer is a bytes.Buffer that several loggers may write to.
type syncBuffer struct {
	buffer bytes.Buffer
	mu     sync.Mutex
}

func (b *syncBuffer) Write(p []byte) (int, error) {
	b.mu.Lock()
	defer b.mu.Unlock()

	return b.buffer.Write(p)
}

func (b *syncBuffer) String() string {
	b.mu.Lock()
	defer b.mu.Unlock()

	return b.buffer.String()
}

func TestKafka_Container_Security(T *testing.T) {
	T.Parallel()
	containers.SkipIfNotRunning(T)

	certs := testcerts.New(T)
	trusted := config.ClientTLS{Enabled: true, CAFile: certs.CAFile}

	containers.Run(T, func(ctx context.Context) (*securedKafka, error) {
		return startSecuredKafka(ctx, certs)
	}, func(ctx context.Context, broker *securedKafka) {
		must.NoError(T, broker.createUser(ctx))

		for _, mechanism := range []string{SASLMechanismSCRAMSHA256, SASLMechanismSCRAMSHA512} {
			credentials := SASLConfig{Mechanism: mechanism, Username: saslUsername, Password: saslPassword}

			T.Run("round trips with "+mechanism, func(t *testing.T) {
				t.Parallel()

				cfg := Config{Brokers: []string{broker.secured}, GroupID: "group-" + identifiers.New(), TLS: trusted, SASL: credentials}
				logs, recorder := &syncBuffer{}, tracetest.NewSpanRecorder()
				opts := []Option{
					WithLogger(slog.NewSlogLogger(logging.DebugLevel, slog.WithWriter(logs))),
					WithTracerProvider(sdktrace.NewTracerProvider(sdktrace.WithSpanProcessor(recorder))),
				}

				publishers := NewKafkaPublisherProvider(cfg, opts...)
				t.Cleanup(publishers.Close)

				// The broker applies a new user's credentials after it has
				// acknowledged them.
				must.Wait(t, testwait.InitialSuccess(
					testwait.ErrorFunc(func() error { return publishers.Ping(t.Context()) }),
					testwait.Timeout(30*time.Second),
					testwait.Gap(100*time.Millisecond),
				))

				topic := "topic-" + identifiers.New()
				publisher, err := publishers.NewPublisher(t.Context(), topic)
				must.NoError(t, err)

				// The first publish creates the topic, which takes a moment.
				must.Wait(t, testwait.InitialSuccess(
					testwait.ErrorFunc(func() error { return publisher.Publish(t.Context(), []byte("hello")) }),
					testwait.Timeout(30*time.Second),
					testwait.Gap(100*time.Millisecond),
				))

				received := make(chan string, 1)
				consumer, err := NewKafkaConsumerProvider(cfg, opts...).NewConsumer(t.Context(), topic, func(_ context.Context, msg messagequeue.Message) error {
					select {
					case received <- string(msg.Body):
					default:
					}

					return nil
				})
				must.NoError(t, err)

				go func() { _ = consumer.Consume(t.Context()) }()

				select {
				case body := <-received:
					test.EqOp(t, "hello", body)
				case <-time.After(time.Minute):
					t.Fatal("the message never arrived")
				}

				must.NoError(t, consumer.Close(t.Context()))

				spans := recorder.Ended()
				must.SliceNotEmpty(t, spans)
				must.StrContains(t, logs.String(), "setting up kafka")
				test.StrNotContains(t, logs.String(), saslPassword)

				for _, span := range spans {
					test.StrNotContains(t, fmt.Sprint(span.Name(), span.Attributes(), span.Events(), span.Status()), saslPassword)
				}
			})

			for name, wrong := range map[string]Config{
				"wrong password": {TLS: trusted, SASL: SASLConfig{Mechanism: mechanism, Username: saslUsername, Password: "wrong-password"}},
				"no TLS":         {SASL: credentials},
				"untrusted CA":   {TLS: config.ClientTLS{Enabled: true}, SASL: credentials},
			} {
				wrong.Brokers = []string{broker.secured}

				T.Run(fmt.Sprintf("Ping fails with %s, %s", mechanism, name), func(t *testing.T) {
					t.Parallel()

					err := NewKafkaPublisherProvider(wrong).Ping(t.Context())
					must.Error(t, err)
					test.StrNotContains(t, err.Error(), "wrong-password")
					test.StrNotContains(t, err.Error(), saslPassword)
				})
			}
		}
	})
}
