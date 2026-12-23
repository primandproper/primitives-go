package aws

import (
	"context"
	"testing"

	"github.com/aws/aws-sdk-go-v2/aws"
	"github.com/aws/aws-sdk-go-v2/service/kms"
	"github.com/shoenig/test"
	"github.com/shoenig/test/must"
)

// fakeKMSAPI stands in for *kms.Client, recording the SDK request sdkClient
// built and replaying a canned SDK response.
type fakeKMSAPI struct {
	encryptIn  *kms.EncryptInput
	decryptIn  *kms.DecryptInput
	encryptOut *kms.EncryptOutput
	decryptOut *kms.DecryptOutput
	err        error
}

func (f *fakeKMSAPI) Encrypt(_ context.Context, in *kms.EncryptInput, _ ...func(*kms.Options)) (*kms.EncryptOutput, error) {
	f.encryptIn = in

	return f.encryptOut, f.err
}

func (f *fakeKMSAPI) Decrypt(_ context.Context, in *kms.DecryptInput, _ ...func(*kms.Options)) (*kms.DecryptOutput, error) {
	f.decryptIn = in

	return f.decryptOut, f.err
}

func TestSDKClient_Encrypt(T *testing.T) {
	T.Parallel()

	T.Run("translates the call to an EncryptInput and returns the blob", func(t *testing.T) {
		t.Parallel()

		api := &fakeKMSAPI{encryptOut: &kms.EncryptOutput{CiphertextBlob: []byte("wrapped")}}
		c := &sdkClient{api: api}
		ec := map[string]string{associatedDataContextKey: "c3ViamVjdA=="}

		got, err := c.Encrypt(t.Context(), "alias/platform", []byte("data-key"), ec)
		must.NoError(t, err)
		test.Eq(t, []byte("wrapped"), got)

		must.NotNil(t, api.encryptIn)
		test.EqOp(t, "alias/platform", aws.ToString(api.encryptIn.KeyId))
		test.Eq(t, []byte("data-key"), api.encryptIn.Plaintext)
		test.MapEq(t, ec, api.encryptIn.EncryptionContext)
	})

	T.Run("returns the SDK's error as it arrived", func(t *testing.T) {
		t.Parallel()

		c := &sdkClient{api: &fakeKMSAPI{err: errKMS}}

		got, err := c.Encrypt(t.Context(), "alias/platform", []byte("data-key"), nil)
		test.ErrorIs(t, err, errKMS)
		test.Nil(t, got)
	})
}

func TestSDKClient_Decrypt(T *testing.T) {
	T.Parallel()

	T.Run("translates the call to a DecryptInput naming the key and returns the plaintext", func(t *testing.T) {
		t.Parallel()

		api := &fakeKMSAPI{decryptOut: &kms.DecryptOutput{Plaintext: []byte("data-key")}}
		c := &sdkClient{api: api}
		ec := map[string]string{associatedDataContextKey: "c3ViamVjdA=="}

		got, err := c.Decrypt(t.Context(), "alias/platform", []byte("wrapped"), ec)
		must.NoError(t, err)
		test.Eq(t, []byte("data-key"), got)

		must.NotNil(t, api.decryptIn)
		test.EqOp(t, "alias/platform", aws.ToString(api.decryptIn.KeyId))
		test.Eq(t, []byte("wrapped"), api.decryptIn.CiphertextBlob)
		test.MapEq(t, ec, api.decryptIn.EncryptionContext)
	})

	T.Run("returns the SDK's error as it arrived", func(t *testing.T) {
		t.Parallel()

		c := &sdkClient{api: &fakeKMSAPI{err: errKMS}}

		got, err := c.Decrypt(t.Context(), "alias/platform", []byte("wrapped"), nil)
		test.ErrorIs(t, err, errKMS)
		test.Nil(t, got)
	})
}
