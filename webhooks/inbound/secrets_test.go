package inbound

import (
	"context"
	"net/http"
	"net/url"
	"sync"
	"testing"

	"github.com/primandproper/primitives-go/v3/cryptography/hashing"
	"github.com/primandproper/primitives-go/v3/cryptography/hashing/hmac"
	platformerrors "github.com/primandproper/primitives-go/v3/errors"
	"github.com/primandproper/primitives-go/v3/secrets"
	secretsmock "github.com/primandproper/primitives-go/v3/secrets/mock"

	"github.com/shoenig/test"
	"github.com/shoenig/test/must"
)

const (
	currentSecretName  = "webhook-secret"
	previousSecretName = "webhook-secret-previous"
)

var errStoreDown = platformerrors.New("the secret store is down")

// secretStore is a secret store a test can write to while a verifier reads it.
type secretStore struct {
	values map[string]string
	errs   map[string]error
	mu     sync.Mutex
}

func newSecretStore(values map[string]string) *secretStore {
	return &secretStore{values: values, errs: map[string]error{}}
}

func (s *secretStore) set(name, value string) {
	s.mu.Lock()
	defer s.mu.Unlock()

	s.values[name] = value
}

func (s *secretStore) remove(name string) {
	s.mu.Lock()
	defer s.mu.Unlock()

	delete(s.values, name)
}

func (s *secretStore) source() *secretsmock.SecretSourceMock {
	return &secretsmock.SecretSourceMock{
		GetSecretFunc: func(_ context.Context, name string) (string, error) {
			s.mu.Lock()
			defer s.mu.Unlock()

			if err := s.errs[name]; err != nil {
				return "", err
			}

			value, ok := s.values[name]
			if !ok {
				return "", secrets.ErrSecretNotFound
			}

			return value, nil
		},
	}
}

func TestWithSecretSource(T *testing.T) {
	T.Parallel()

	const twilioURL = "https://example.com/hooks/twilio"

	params := url.Values{"Body": {"hello"}, "MessageSid": {"SM123"}}
	body := []byte(params.Encode())

	// Every scheme this package ships, each with how its provider signs.
	schemes := map[string]struct {
		build func(secret string, opts ...VerifierOption) (Verifier, error)
		sign  func(t *testing.T, secret string) http.Header
	}{
		"timestamped": {
			build: func(secret string, opts ...VerifierOption) (Verifier, error) {
				return NewStripeVerifier(secret, append(opts, WithVerificationTime(signedAt))...)
			},
			sign: func(_ *testing.T, secret string) http.Header {
				return signedHeaders(StripeSignatureHeader, timestampedHeader(signedAt, body, secret))
			},
		},
		"hmac": {
			build: func(secret string, opts ...VerifierOption) (Verifier, error) {
				return NewGitHubVerifier(secret, opts...)
			},
			sign: func(_ *testing.T, secret string) http.Header {
				return signedHeaders(GitHubSignatureHeader, "sha256="+hashing.Hex(hmac.NewHMACSHA256Hasher([]byte(secret)), body))
			},
		},
		"twilio": {
			build: func(secret string, opts ...VerifierOption) (Verifier, error) {
				return NewTwilioVerifier(secret, twilioURL, opts...)
			},
			sign: func(t *testing.T, secret string) http.Header {
				t.Helper()

				return signedHeaders(TwilioSignatureHeader, signTwilio(t, secret, twilioURL, params))
			},
		},
	}

	for name, scheme := range schemes {
		T.Run(name, func(t *testing.T) {
			t.Parallel()

			t.Run("follows a rotation without being rebuilt", func(t *testing.T) {
				t.Parallel()

				store := newSecretStore(map[string]string{currentSecretName: "old"})

				verifier, err := scheme.build("", WithSecretSource(store.source(), currentSecretName, previousSecretName))
				must.NoError(t, err)

				test.NoError(t, verifier.Verify(t.Context(), scheme.sign(t, "old"), body))
				test.ErrorIs(t, verifier.Verify(t.Context(), scheme.sign(t, "new"), body), ErrInvalidSignature)

				store.set(previousSecretName, "old")
				store.set(currentSecretName, "new")

				test.NoError(t, verifier.Verify(t.Context(), scheme.sign(t, "new"), body))
				test.NoError(t, verifier.Verify(t.Context(), scheme.sign(t, "old"), body))

				store.remove(previousSecretName)

				test.NoError(t, verifier.Verify(t.Context(), scheme.sign(t, "new"), body))
				test.ErrorIs(t, verifier.Verify(t.Context(), scheme.sign(t, "old"), body), ErrInvalidSignature)
			})

			// A MAC under an empty key is one anybody can compute.
			t.Run("does not verify under an empty previous secret", func(t *testing.T) {
				t.Parallel()

				store := newSecretStore(map[string]string{currentSecretName: "current", previousSecretName: ""})

				verifier, err := scheme.build("", WithSecretSource(store.source(), currentSecretName, previousSecretName))
				must.NoError(t, err)

				test.NoError(t, verifier.Verify(t.Context(), scheme.sign(t, "current"), body))
				test.ErrorIs(t, verifier.Verify(t.Context(), scheme.sign(t, ""), body), ErrInvalidSignature)
			})

			// A secret revoked in the store has to stop verifying, so nothing
			// captured at construction may still be accepted.
			t.Run("replaces the secrets given at construction", func(t *testing.T) {
				t.Parallel()

				store := newSecretStore(map[string]string{currentSecretName: "stored"})

				verifier, err := scheme.build("fixed",
					WithAdditionalSecrets("additional"),
					WithSecretSource(store.source(), currentSecretName, ""),
				)
				must.NoError(t, err)

				test.NoError(t, verifier.Verify(t.Context(), scheme.sign(t, "stored"), body))
				test.ErrorIs(t, verifier.Verify(t.Context(), scheme.sign(t, "fixed"), body), ErrInvalidSignature)
				test.ErrorIs(t, verifier.Verify(t.Context(), scheme.sign(t, "additional"), body), ErrInvalidSignature)
			})

			t.Run("reports a secret it could not resolve as unavailable", func(t *testing.T) {
				t.Parallel()

				for _, down := range []string{currentSecretName, previousSecretName} {
					store := newSecretStore(map[string]string{currentSecretName: "current"})
					store.errs[down] = errStoreDown

					verifier, err := scheme.build("", WithSecretSource(store.source(), currentSecretName, previousSecretName))
					must.NoError(t, err)

					err = verifier.Verify(t.Context(), scheme.sign(t, "current"), body)
					test.ErrorIs(t, err, ErrSecretUnavailable)
					test.ErrorIs(t, err, errStoreDown)
					test.False(t, platformerrors.Is(err, ErrInvalidSignature))
				}
			})

			t.Run("reports a missing or empty current secret as unavailable", func(t *testing.T) {
				t.Parallel()

				for _, values := range []map[string]string{{}, {currentSecretName: ""}} {
					verifier, err := scheme.build("", WithSecretSource(newSecretStore(values).source(), currentSecretName, ""))
					must.NoError(t, err)

					test.ErrorIs(t, verifier.Verify(t.Context(), scheme.sign(t, ""), body), ErrSecretUnavailable)
				}
			})

			// The endpoint is public, so a request that carries no signature
			// must not reach the secret store.
			t.Run("does not read the store for an unsigned request", func(t *testing.T) {
				t.Parallel()

				source := newSecretStore(map[string]string{currentSecretName: "current"}).source()

				verifier, err := scheme.build("", WithSecretSource(source, currentSecretName, ""))
				must.NoError(t, err)

				test.ErrorIs(t, verifier.Verify(t.Context(), nil, body), ErrInvalidSignature)
				test.SliceLen(t, 0, source.GetSecretCalls())
			})

			t.Run("refuses to build without a source or a current name", func(t *testing.T) {
				t.Parallel()

				_, err := scheme.build("fixed", WithSecretSource(nil, currentSecretName, ""))
				test.ErrorIs(t, err, platformerrors.ErrNilInputParameter)

				_, err = scheme.build("fixed", WithSecretSource(newSecretStore(nil).source(), "", previousSecretName))
				test.ErrorIs(t, err, platformerrors.ErrEmptyInputParameter)
			})
		})
	}
}
