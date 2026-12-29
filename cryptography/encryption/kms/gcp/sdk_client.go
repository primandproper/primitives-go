package gcp

import (
	"context"

	"cloud.google.com/go/kms/apiv1/kmspb"
	gax "github.com/googleapis/gax-go/v2"
)

// kmsAPI is the slice of *kms.KeyManagementClient that sdkClient calls. It is
// unexported so the SDK's request and response types stay out of this
// package's API, and an interface so the translation sdkClient does can be
// tested without Google Cloud.
type kmsAPI interface {
	Encrypt(ctx context.Context, req *kmspb.EncryptRequest, opts ...gax.CallOption) (*kmspb.EncryptResponse, error)
	Decrypt(ctx context.Context, req *kmspb.DecryptRequest, opts ...gax.CallOption) (*kmspb.DecryptResponse, error)
	Close() error
}

// sdkClient is the CryptoKeyClient NewKeyWrapper builds over the Cloud KMS
// SDK's client when it is given none. It translates, and decides nothing.
type sdkClient struct {
	api kmsAPI
}

var _ CryptoKeyClient = (*sdkClient)(nil)

func (c *sdkClient) Encrypt(ctx context.Context, keyName string, plaintext, additionalAuthenticatedData []byte) ([]byte, error) {
	resp, err := c.api.Encrypt(ctx, &kmspb.EncryptRequest{
		Name:                        keyName,
		Plaintext:                   plaintext,
		AdditionalAuthenticatedData: additionalAuthenticatedData,
	})
	if err != nil {
		return nil, err
	}

	return resp.GetCiphertext(), nil
}

func (c *sdkClient) Decrypt(ctx context.Context, keyName string, ciphertext, additionalAuthenticatedData []byte) ([]byte, error) {
	resp, err := c.api.Decrypt(ctx, &kmspb.DecryptRequest{
		Name:                        keyName,
		Ciphertext:                  ciphertext,
		AdditionalAuthenticatedData: additionalAuthenticatedData,
	})
	if err != nil {
		return nil, err
	}

	return resp.GetPlaintext(), nil
}

func (c *sdkClient) Close() error {
	return c.api.Close()
}
