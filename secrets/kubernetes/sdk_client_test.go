package kubernetes

import (
	"context"
	"errors"
	"net/http"
	"net/http/httptest"
	"os"
	"path/filepath"
	"testing"

	"github.com/primandproper/primitives-go/v3/secrets"

	"github.com/shoenig/test"
	"github.com/shoenig/test/must"
	corev1 "k8s.io/api/core/v1"
	apierrors "k8s.io/apimachinery/pkg/api/errors"
	metav1 "k8s.io/apimachinery/pkg/apis/meta/v1"
	"k8s.io/apimachinery/pkg/runtime/schema"
)

// fakeSecretsAPI stands in for client-go's namespaced secrets client, recording
// the name sdkClient asked for and replaying a canned response.
type fakeSecretsAPI struct {
	secret   *corev1.Secret
	err      error
	lastName string
}

func (f *fakeSecretsAPI) Get(_ context.Context, name string, _ metav1.GetOptions) (*corev1.Secret, error) {
	f.lastName = name

	return f.secret, f.err
}

func TestSDKClient_GetSecret(T *testing.T) {
	T.Parallel()

	T.Run("asks for the named secret and returns its data", func(t *testing.T) {
		t.Parallel()

		data := map[string][]byte{"password": []byte("s3cret")}
		api := &fakeSecretsAPI{secret: &corev1.Secret{Data: data}}
		c := &sdkClient{api: api}

		got, err := c.GetSecret(t.Context(), "db-creds")
		must.NoError(t, err)
		test.Eq(t, data, got)
		test.EqOp(t, "db-creds", api.lastName)
	})

	T.Run("reports a missing secret as not found, keeping the API server's error", func(t *testing.T) {
		t.Parallel()

		notFound := apierrors.NewNotFound(schema.GroupResource{Resource: "secrets"}, "db-creds")
		// client-go returns an empty secret, not nil, alongside an error.
		c := &sdkClient{api: &fakeSecretsAPI{secret: &corev1.Secret{}, err: notFound}}

		got, err := c.GetSecret(t.Context(), "db-creds")
		test.ErrorIs(t, err, secrets.ErrSecretNotFound)
		test.ErrorIs(t, err, notFound)
		test.Nil(t, got)
	})

	T.Run("returns any other error as it arrived", func(t *testing.T) {
		t.Parallel()

		forbidden := apierrors.NewForbidden(schema.GroupResource{Resource: "secrets"}, "db-creds", errors.New("no access"))
		c := &sdkClient{api: &fakeSecretsAPI{err: forbidden}}

		got, err := c.GetSecret(t.Context(), "db-creds")
		test.ErrorIs(t, err, forbidden)
		test.False(t, errors.Is(err, secrets.ErrSecretNotFound))
		test.Nil(t, got)
	})
}

// TestNewSecretSource_NilClient drives the client NewSecretSource builds for
// itself against a stand-in API server, so the wiring from kubeconfig to
// adapter is covered and not only the adapter.
func TestNewSecretSource_NilClient(T *testing.T) {
	T.Parallel()

	mux := http.NewServeMux()
	mux.HandleFunc("GET /api/v1/namespaces/production/secrets/{name}", func(w http.ResponseWriter, r *http.Request) {
		w.Header().Set("Content-Type", "application/json")

		if r.PathValue("name") != "db-creds" {
			w.WriteHeader(http.StatusNotFound)
			_, _ = w.Write([]byte(`{"kind":"Status","apiVersion":"v1","status":"Failure","reason":"NotFound","code":404}`))

			return
		}

		// "czNjcmV0" is base64 for "s3cret".
		_, _ = w.Write([]byte(`{"kind":"Secret","apiVersion":"v1","metadata":{"name":"db-creds"},"data":{"password":"czNjcmV0"}}`))
	})

	server := httptest.NewServer(mux)
	T.Cleanup(server.Close)

	kubeconfig := filepath.Join(T.TempDir(), "kubeconfig")
	must.NoError(T, os.WriteFile(kubeconfig, []byte(`apiVersion: v1
kind: Config
clusters: [{name: test, cluster: {server: "`+server.URL+`"}}]
contexts: [{name: test, context: {cluster: test}}]
current-context: test
`), 0o600))

	source, err := NewSecretSource(T.Context(), &Config{Namespace: "production", Kubeconfig: kubeconfig}, nil)
	must.NoError(T, err)

	T.Run("reads a key from the configured namespace", func(t *testing.T) {
		t.Parallel()

		got, getErr := source.GetSecret(t.Context(), "db-creds/password")
		must.NoError(t, getErr)
		test.EqOp(t, "s3cret", got)
	})

	T.Run("a missing secret is not found", func(t *testing.T) {
		t.Parallel()

		_, getErr := source.GetSecret(t.Context(), "nope/password")
		test.ErrorIs(t, getErr, secrets.ErrSecretNotFound)
		test.True(t, apierrors.IsNotFound(getErr))
	})

	T.Run("a missing key is not found", func(t *testing.T) {
		t.Parallel()

		_, getErr := source.GetSecret(t.Context(), "db-creds/nope")
		test.ErrorIs(t, getErr, secrets.ErrSecretNotFound)
		test.StrContains(t, getErr.Error(), `key "nope"`)
	})
}
