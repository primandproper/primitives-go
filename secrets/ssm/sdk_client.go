package ssm

import (
	"context"
	stderrors "errors"

	"github.com/primandproper/primitives-go/v3/errors"
	"github.com/primandproper/primitives-go/v3/secrets"

	"github.com/aws/aws-sdk-go-v2/aws"
	"github.com/aws/aws-sdk-go-v2/service/ssm"
	ssmtypes "github.com/aws/aws-sdk-go-v2/service/ssm/types"
)

// ssmAPI is the slice of *ssm.Client that sdkClient calls. It is unexported so
// the SDK's request and response types stay out of this package's API, and an
// interface so the translation sdkClient does can be tested without AWS.
type ssmAPI interface {
	GetParameter(ctx context.Context, params *ssm.GetParameterInput, optFns ...func(*ssm.Options)) (*ssm.GetParameterOutput, error)
}

// sdkClient is the GetParameterAPI NewSecretSource builds over the AWS SDK's
// SSM client when it is given none.
type sdkClient struct {
	api ssmAPI
}

var _ GetParameterAPI = (*sdkClient)(nil)

func (c *sdkClient) GetParameter(ctx context.Context, name string) (string, error) {
	out, err := c.api.GetParameter(ctx, &ssm.GetParameterInput{
		Name:           aws.String(name),
		WithDecryption: aws.Bool(true),
	})
	if err != nil {
		// Mapped, not passed through: secrets.ErrSecretNotFound exists so a
		// caller can tell "no such secret" from "could not reach the provider"
		// without knowing which provider it got, and a raw ParameterNotFound
		// breaks that contract the moment the deployment switches backends.
		// The SDK's error is kept alongside it, for the log line.
		if _, ok := stderrors.AsType[*ssmtypes.ParameterNotFound](err); ok {
			return "", errors.Join(secrets.ErrSecretNotFound, err)
		}

		return "", err
	}

	if out.Parameter == nil {
		return "", secrets.ErrSecretNotFound
	}

	return aws.ToString(out.Parameter.Value), nil
}
