package gcp

import (
	"context"

	"github.com/primandproper/primitives-go/v3/errors"
	"github.com/primandproper/primitives-go/v3/secrets"

	"cloud.google.com/go/secretmanager/apiv1/secretmanagerpb"
	gax "github.com/googleapis/gax-go/v2"
	"google.golang.org/grpc/codes"
	"google.golang.org/grpc/status"
)

// secretManagerAPI is the slice of *secretmanager.Client that sdkClient calls.
// It is unexported so the SDK's request and response types stay out of this
// package's API, and an interface so the translation sdkClient does can be
// tested without Google Cloud.
type secretManagerAPI interface {
	AccessSecretVersion(ctx context.Context, req *secretmanagerpb.AccessSecretVersionRequest, opts ...gax.CallOption) (*secretmanagerpb.AccessSecretVersionResponse, error)
	Close() error
}

// sdkClient is the SecretVersionAccessor NewSecretSource builds over the
// Secret Manager SDK's client when it is given none.
type sdkClient struct {
	api secretManagerAPI
}

var _ SecretVersionAccessor = (*sdkClient)(nil)

func (c *sdkClient) AccessSecretVersion(ctx context.Context, name string) ([]byte, error) {
	resp, err := c.api.AccessSecretVersion(ctx, &secretmanagerpb.AccessSecretVersionRequest{Name: name})
	if err != nil {
		// Mapped, not passed through: secrets.ErrSecretNotFound exists so a
		// caller can tell "no such secret" from "could not reach the provider"
		// without knowing which provider it got. The SDK's error is kept
		// alongside it, for the log line.
		if status.Code(err) == codes.NotFound {
			return nil, errors.Join(secrets.ErrSecretNotFound, err)
		}

		return nil, err
	}

	// The payload is what is checked, not its data: protobuf decodes a payload
	// of zero bytes to nil data, and that is a secret whose value is empty.
	payload := resp.GetPayload()
	if payload == nil {
		return nil, secrets.ErrSecretNotFound
	}

	return payload.GetData(), nil
}

func (c *sdkClient) Close() error {
	return c.api.Close()
}
