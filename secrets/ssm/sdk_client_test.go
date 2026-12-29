package ssm

import (
	"context"
	"errors"
	"testing"

	"github.com/primandproper/primitives-go/v3/secrets"

	"github.com/aws/aws-sdk-go-v2/aws"
	"github.com/aws/aws-sdk-go-v2/service/ssm"
	"github.com/aws/aws-sdk-go-v2/service/ssm/types"
	"github.com/shoenig/test"
	"github.com/shoenig/test/must"
)

// fakeSSMAPI stands in for *ssm.Client, recording the SDK request sdkClient
// built and replaying a canned SDK response.
type fakeSSMAPI struct {
	input  *ssm.GetParameterInput
	output *ssm.GetParameterOutput
	err    error
}

func (f *fakeSSMAPI) GetParameter(_ context.Context, input *ssm.GetParameterInput, _ ...func(*ssm.Options)) (*ssm.GetParameterOutput, error) {
	f.input = input

	return f.output, f.err
}

func TestSDKClient_GetParameter(T *testing.T) {
	T.Parallel()

	T.Run("asks for the named parameter, decrypted, and returns its value", func(t *testing.T) {
		t.Parallel()

		api := &fakeSSMAPI{output: &ssm.GetParameterOutput{
			Parameter: &types.Parameter{Value: aws.String("param-value")},
		}}
		c := &sdkClient{api: api}

		got, err := c.GetParameter(t.Context(), "/myapp/MY_PARAM")
		must.NoError(t, err)
		test.EqOp(t, "param-value", got)

		must.NotNil(t, api.input)
		test.EqOp(t, "/myapp/MY_PARAM", aws.ToString(api.input.Name))
		must.NotNil(t, api.input.WithDecryption)
		test.True(t, *api.input.WithDecryption)
	})

	T.Run("reports ParameterNotFound as not found, keeping the SDK's error", func(t *testing.T) {
		t.Parallel()

		notFound := &types.ParameterNotFound{Message: aws.String("no such parameter")}
		c := &sdkClient{api: &fakeSSMAPI{err: notFound}}

		got, err := c.GetParameter(t.Context(), "/myapp/MISSING")
		must.Error(t, err)
		test.ErrorIs(t, err, secrets.ErrSecretNotFound)

		_, kept := errors.AsType[*types.ParameterNotFound](err)
		test.True(t, kept)
		test.EqOp(t, "", got)
	})

	T.Run("reports a response with no parameter as not found", func(t *testing.T) {
		t.Parallel()

		c := &sdkClient{api: &fakeSSMAPI{output: &ssm.GetParameterOutput{}}}

		got, err := c.GetParameter(t.Context(), "/myapp/MISSING")
		test.ErrorIs(t, err, secrets.ErrSecretNotFound)
		test.EqOp(t, "", got)
	})

	T.Run("returns any other error as it arrived", func(t *testing.T) {
		t.Parallel()

		errThrottled := errors.New("throttled")
		c := &sdkClient{api: &fakeSSMAPI{err: errThrottled}}

		got, err := c.GetParameter(t.Context(), "/myapp/MY_PARAM")
		test.ErrorIs(t, err, errThrottled)
		test.False(t, errors.Is(err, secrets.ErrSecretNotFound))
		test.EqOp(t, "", got)
	})
}
