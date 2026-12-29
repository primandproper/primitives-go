package aws

import (
	"context"

	"github.com/aws/aws-sdk-go-v2/aws"
	"github.com/aws/aws-sdk-go-v2/service/kms"
)

// kmsAPI is the slice of *kms.Client that sdkClient calls. It is unexported so
// the SDK's request and response types stay out of this package's API, and an
// interface so the translation sdkClient does can be tested without AWS.
type kmsAPI interface {
	Encrypt(ctx context.Context, params *kms.EncryptInput, optFns ...func(*kms.Options)) (*kms.EncryptOutput, error)
	Decrypt(ctx context.Context, params *kms.DecryptInput, optFns ...func(*kms.Options)) (*kms.DecryptOutput, error)
}

// sdkClient is the CryptoKeyClient NewKeyWrapper builds over the AWS SDK's KMS
// client when it is given none. It translates, and decides nothing.
type sdkClient struct {
	api kmsAPI
}

var _ CryptoKeyClient = (*sdkClient)(nil)

func (c *sdkClient) Encrypt(ctx context.Context, keyID string, plaintext []byte, encryptionContext map[string]string) ([]byte, error) {
	out, err := c.api.Encrypt(ctx, &kms.EncryptInput{
		KeyId:             aws.String(keyID),
		Plaintext:         plaintext,
		EncryptionContext: encryptionContext,
	})
	if err != nil {
		return nil, err
	}

	return out.CiphertextBlob, nil
}

func (c *sdkClient) Decrypt(ctx context.Context, keyID string, ciphertext []byte, encryptionContext map[string]string) ([]byte, error) {
	// KeyId is sent although KMS can read it out of the blob; see
	// KeyWrapper.Unwrap for why that matters.
	out, err := c.api.Decrypt(ctx, &kms.DecryptInput{
		CiphertextBlob:    ciphertext,
		KeyId:             aws.String(keyID),
		EncryptionContext: encryptionContext,
	})
	if err != nil {
		return nil, err
	}

	return out.Plaintext, nil
}
