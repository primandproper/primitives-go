package kubernetes

import (
	"context"

	"github.com/primandproper/primitives-go/v3/errors"
	"github.com/primandproper/primitives-go/v3/secrets"

	corev1 "k8s.io/api/core/v1"
	apierrors "k8s.io/apimachinery/pkg/api/errors"
	metav1 "k8s.io/apimachinery/pkg/apis/meta/v1"
)

// secretsAPI is the slice of client-go's namespaced secrets client that
// sdkClient calls. It is unexported so Kubernetes' types stay out of this
// package's API, and an interface so the translation sdkClient does can be
// tested without an API server.
type secretsAPI interface {
	Get(ctx context.Context, name string, opts metav1.GetOptions) (*corev1.Secret, error)
}

// sdkClient is the SecretGetter NewSecretSource builds over client-go when it
// is given none.
type sdkClient struct {
	api secretsAPI
}

var _ SecretGetter = (*sdkClient)(nil)

func (c *sdkClient) GetSecret(ctx context.Context, name string) (map[string][]byte, error) {
	secret, err := c.api.Get(ctx, name, metav1.GetOptions{})
	if err != nil {
		// Mapped, not passed through: secrets.ErrSecretNotFound exists so a
		// caller can tell "no such secret" from "could not reach the provider"
		// without knowing which provider it got. The API server's error is kept
		// alongside it, for the log line.
		if apierrors.IsNotFound(err) {
			return nil, errors.Join(secrets.ErrSecretNotFound, err)
		}

		return nil, err
	}

	return secret.Data, nil
}
