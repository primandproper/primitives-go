package pubsub

import (
	"context"
	"testing"
	"time"

	"cloud.google.com/go/pubsub/v2"
	"cloud.google.com/go/pubsub/v2/apiv1/pubsubpb"
	"github.com/shoenig/test"
	"github.com/shoenig/test/must"
	"google.golang.org/api/option"
	"google.golang.org/grpc"
	"google.golang.org/grpc/codes"
	"google.golang.org/grpc/credentials/insecure"
	"google.golang.org/grpc/status"
)

// emulatorClientOptions points a provider's client at a Pub/Sub emulator, with
// the settings the client library applies for PUBSUB_EMULATOR_HOST, so parallel
// tests need not share a process-wide environment variable.
func emulatorClientOptions(endpoint string) Option {
	return withClientOptions(
		option.WithEndpoint(endpoint),
		option.WithoutAuthentication(),
		option.WithGRPCDialOption(grpc.WithTransportCredentials(insecure.NewCredentials())),
	)
}

// offlineClientOptions points a provider's client at an address nothing listens
// on. gRPC dials lazily, so the provider builds without a network and only a
// call that reaches the wire fails.
func offlineClientOptions() Option {
	return emulatorClientOptions("localhost:0")
}

// assertClientClosed checks that client has been closed: a call through a
// closed connection fails locally with Canceled, where one through an open
// connection to nowhere fails with Unavailable or the deadline.
func assertClientClosed(t *testing.T, client *pubsub.Client) {
	t.Helper()

	ctx, cancel := context.WithTimeout(t.Context(), 5*time.Second)
	defer cancel()

	_, err := client.TopicAdminClient.GetTopic(ctx, &pubsubpb.GetTopicRequest{Topic: "projects/test-project/topics/t"})
	must.Error(t, err)
	test.EqOp(t, codes.Canceled, status.Code(err))
}

func TestNewClient(T *testing.T) {
	T.Parallel()

	T.Run("builds a client for the configured project", func(t *testing.T) {
		t.Parallel()

		client, err := newClient(t.Context(), Config{ProjectID: "test-project"}, newOptions([]Option{offlineClientOptions()}))
		must.NoError(t, err)
		must.NotNil(t, client)
		t.Cleanup(func() { _ = client.Close() })

		test.EqOp(t, "test-project", client.Project())
	})

	// The client library refuses an empty project too, but validating first is
	// what reports it as configuration rather than as a client failure.
	T.Run("without a project ID", func(t *testing.T) {
		t.Parallel()

		client, err := newClient(t.Context(), Config{}, newOptions([]Option{offlineClientOptions()}))
		test.Error(t, err)
		test.Nil(t, client)
		test.ErrorContains(t, err, "validating pubsub config")
	})

	T.Run("surfaces a client the library will not build", func(t *testing.T) {
		t.Parallel()

		// The library rejects credentials alongside WithoutAuthentication.
		client, err := newClient(t.Context(), Config{ProjectID: "test-project"}, newOptions([]Option{
			offlineClientOptions(),
			withClientOptions(option.WithAPIKey("key")),
		}))
		test.Error(t, err)
		test.Nil(t, client)
		test.ErrorContains(t, err, "establishing pubsub client")
	})
}
