package gcp

import (
	"context"
	"testing"

	"cloud.google.com/go/kms/apiv1/kmspb"
	gax "github.com/googleapis/gax-go/v2"
	"github.com/shoenig/test"
	"github.com/shoenig/test/must"
)

// fakeKMSAPI stands in for *kms.KeyManagementClient, recording the SDK request
// sdkClient built and replaying a canned SDK response.
type fakeKMSAPI struct {
	encryptReq  *kmspb.EncryptRequest
	decryptReq  *kmspb.DecryptRequest
	encryptResp *kmspb.EncryptResponse
	decryptResp *kmspb.DecryptResponse
	err         error
	closeErr    error
	closed      bool
}

func (f *fakeKMSAPI) Encrypt(_ context.Context, req *kmspb.EncryptRequest, _ ...gax.CallOption) (*kmspb.EncryptResponse, error) {
	f.encryptReq = req

	return f.encryptResp, f.err
}

func (f *fakeKMSAPI) Decrypt(_ context.Context, req *kmspb.DecryptRequest, _ ...gax.CallOption) (*kmspb.DecryptResponse, error) {
	f.decryptReq = req

	return f.decryptResp, f.err
}

func (f *fakeKMSAPI) Close() error {
	f.closed = true

	return f.closeErr
}

func TestSDKClient_Encrypt(T *testing.T) {
	T.Parallel()

	T.Run("translates the call to an EncryptRequest and returns the ciphertext", func(t *testing.T) {
		t.Parallel()

		api := &fakeKMSAPI{encryptResp: &kmspb.EncryptResponse{Ciphertext: []byte("wrapped")}}
		c := &sdkClient{api: api}

		got, err := c.Encrypt(t.Context(), testKeyName, []byte("data-key"), []byte{0x00, 0xff})
		must.NoError(t, err)
		test.Eq(t, []byte("wrapped"), got)

		must.NotNil(t, api.encryptReq)
		test.EqOp(t, testKeyName, api.encryptReq.GetName())
		test.Eq(t, []byte("data-key"), api.encryptReq.GetPlaintext())
		test.Eq(t, []byte{0x00, 0xff}, api.encryptReq.GetAdditionalAuthenticatedData())
	})

	T.Run("returns the SDK's error as it arrived", func(t *testing.T) {
		t.Parallel()

		c := &sdkClient{api: &fakeKMSAPI{err: errKMS}}

		got, err := c.Encrypt(t.Context(), testKeyName, []byte("data-key"), nil)
		test.ErrorIs(t, err, errKMS)
		test.Nil(t, got)
	})
}

func TestSDKClient_Decrypt(T *testing.T) {
	T.Parallel()

	T.Run("translates the call to a DecryptRequest and returns the plaintext", func(t *testing.T) {
		t.Parallel()

		api := &fakeKMSAPI{decryptResp: &kmspb.DecryptResponse{Plaintext: []byte("data-key")}}
		c := &sdkClient{api: api}

		got, err := c.Decrypt(t.Context(), testKeyName, []byte("wrapped"), []byte("subject-42"))
		must.NoError(t, err)
		test.Eq(t, []byte("data-key"), got)

		must.NotNil(t, api.decryptReq)
		test.EqOp(t, testKeyName, api.decryptReq.GetName())
		test.Eq(t, []byte("wrapped"), api.decryptReq.GetCiphertext())
		test.Eq(t, []byte("subject-42"), api.decryptReq.GetAdditionalAuthenticatedData())
	})

	T.Run("returns the SDK's error as it arrived", func(t *testing.T) {
		t.Parallel()

		c := &sdkClient{api: &fakeKMSAPI{err: errKMS}}

		got, err := c.Decrypt(t.Context(), testKeyName, []byte("wrapped"), nil)
		test.ErrorIs(t, err, errKMS)
		test.Nil(t, got)
	})
}

func TestSDKClient_Close(T *testing.T) {
	T.Parallel()

	T.Run("closes the SDK client and reports its error", func(t *testing.T) {
		t.Parallel()

		api := &fakeKMSAPI{closeErr: errKMS}
		c := &sdkClient{api: api}

		test.ErrorIs(t, c.Close(), errKMS)
		test.True(t, api.closed)
	})
}
