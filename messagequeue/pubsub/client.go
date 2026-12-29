package pubsub

import (
	"context"

	"github.com/primandproper/primitives-go/v3/errors"

	"cloud.google.com/go/pubsub/v2"
)

// newClient builds the Pub/Sub client a provider owns, from the project ID and
// whatever the environment supplies: Application Default Credentials, and
// PUBSUB_EMULATOR_HOST, which the client library honors itself.
//
// The client is the Google SDK's type, and it stays inside this package. A
// caller used to build it and hand it in, which put cloud.google.com/go/pubsub/v2
// — major version and all — in both constructors' signatures.
func newClient(ctx context.Context, cfg Config, o *options) (*pubsub.Client, error) {
	if err := cfg.ValidateWithContext(ctx); err != nil {
		return nil, errors.Wrap(err, "validating pubsub config")
	}

	client, err := pubsub.NewClientWithConfig(ctx, cfg.ProjectID, &pubsub.ClientConfig{
		EnableOpenTelemetryTracing: true,
	}, o.clientOptions...)
	if err != nil {
		return nil, errors.Wrap(err, "establishing pubsub client")
	}

	return client, nil
}
