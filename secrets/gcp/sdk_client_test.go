package gcp

import (
	"context"
	"errors"
	"testing"

	"github.com/primandproper/primitives-go/v3/secrets"

	"cloud.google.com/go/secretmanager/apiv1/secretmanagerpb"
	gax "github.com/googleapis/gax-go/v2"
	"github.com/shoenig/test"
	"github.com/shoenig/test/must"
	"google.golang.org/grpc/codes"
	"google.golang.org/grpc/status"
)

// fakeSecretManagerAPI stands in for *secretmanager.Client, recording the SDK
// request sdkClient built and replaying a canned SDK response.
type fakeSecretManagerAPI struct {
	req      *secretmanagerpb.AccessSecretVersionRequest
	resp     *secretmanagerpb.AccessSecretVersionResponse
	err      error
	closeErr error
	closed   bool
}

func (f *fakeSecretManagerAPI) AccessSecretVersion(_ context.Context, req *secretmanagerpb.AccessSecretVersionRequest, _ ...gax.CallOption) (*secretmanagerpb.AccessSecretVersionResponse, error) {
	f.req = req

	return f.resp, f.err
}

func (f *fakeSecretManagerAPI) Close() error {
	f.closed = true

	return f.closeErr
}

const testResourceName = "projects/test-project/secrets/MY_SECRET/versions/latest"

func TestSDKClient_AccessSecretVersion(T *testing.T) {
	T.Parallel()

	T.Run("asks for the named version and returns its payload", func(t *testing.T) {
		t.Parallel()

		api := &fakeSecretManagerAPI{resp: &secretmanagerpb.AccessSecretVersionResponse{
			Payload: &secretmanagerpb.SecretPayload{Data: []byte("secret-value")},
		}}
		c := &sdkClient{api: api}

		got, err := c.AccessSecretVersion(t.Context(), testResourceName)
		must.NoError(t, err)
		test.Eq(t, []byte("secret-value"), got)

		must.NotNil(t, api.req)
		test.EqOp(t, testResourceName, api.req.GetName())
	})

	T.Run("reports NOT_FOUND as not found, keeping the SDK's error", func(t *testing.T) {
		t.Parallel()

		notFound := status.Error(codes.NotFound, "no such secret")
		c := &sdkClient{api: &fakeSecretManagerAPI{err: notFound}}

		got, err := c.AccessSecretVersion(t.Context(), testResourceName)
		must.Error(t, err)
		test.ErrorIs(t, err, secrets.ErrSecretNotFound)
		test.ErrorIs(t, err, notFound)
		test.Nil(t, got)
	})

	T.Run("a payload of zero bytes is an empty value", func(t *testing.T) {
		t.Parallel()

		source, err := NewSecretSource(t.Context(), &Config{ProjectID: "test-project"}, &sdkClient{api: &fakeSecretManagerAPI{
			resp: &secretmanagerpb.AccessSecretVersionResponse{Payload: &secretmanagerpb.SecretPayload{}},
		}})
		must.NoError(t, err)

		got, err := source.GetSecret(t.Context(), "MY_SECRET")
		must.NoError(t, err)
		test.EqOp(t, "", got)
	})

	T.Run("reports a response with no payload as not found", func(t *testing.T) {
		t.Parallel()

		c := &sdkClient{api: &fakeSecretManagerAPI{resp: &secretmanagerpb.AccessSecretVersionResponse{}}}

		got, err := c.AccessSecretVersion(t.Context(), testResourceName)
		test.ErrorIs(t, err, secrets.ErrSecretNotFound)
		test.Nil(t, got)
	})

	T.Run("returns any other error as it arrived", func(t *testing.T) {
		t.Parallel()

		denied := status.Error(codes.PermissionDenied, "no access")
		c := &sdkClient{api: &fakeSecretManagerAPI{err: denied}}

		got, err := c.AccessSecretVersion(t.Context(), testResourceName)
		test.ErrorIs(t, err, denied)
		test.False(t, errors.Is(err, secrets.ErrSecretNotFound))
		test.Nil(t, got)
	})
}

func TestSDKClient_Close(T *testing.T) {
	T.Parallel()

	T.Run("closes the SDK client and reports its error", func(t *testing.T) {
		t.Parallel()

		errClose := errors.New("closing")
		api := &fakeSecretManagerAPI{closeErr: errClose}
		c := &sdkClient{api: api}

		test.ErrorIs(t, c.Close(), errClose)
		test.True(t, api.closed)
	})
}
