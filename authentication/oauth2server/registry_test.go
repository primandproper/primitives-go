package oauth2server_test

import (
	"context"
	"sync"
	"testing"
	"time"

	"github.com/primandproper/primitives-go/v3/authentication/oauth2server"
	"github.com/primandproper/primitives-go/v3/authentication/oauth2server/memory"

	"github.com/shoenig/test"
	"github.com/shoenig/test/must"
)

// registryStore keeps registrations outside the store it wraps, which never
// hears of them. Only the client methods are overridden.
type registryStore struct {
	oauth2server.Store

	clients map[string]*oauth2server.Client
	mu      sync.Mutex
}

func newRegistryStore() *registryStore {
	return &registryStore{Store: memory.NewStore(), clients: map[string]*oauth2server.Client{}}
}

func (r *registryStore) CreateClient(_ context.Context, client *oauth2server.Client) error {
	r.mu.Lock()
	defer r.mu.Unlock()

	r.clients[client.ID] = client.Clone()

	return nil
}

func (r *registryStore) GetClient(_ context.Context, clientID string) (*oauth2server.Client, error) {
	r.mu.Lock()
	defer r.mu.Unlock()

	client, ok := r.clients[clientID]
	if !ok {
		return nil, oauth2server.ErrNotFound
	}

	if !client.ExpiresAt.IsZero() && !time.Now().Before(client.ExpiresAt) {
		return nil, oauth2server.ErrExpired
	}

	return client.Clone(), nil
}

func TestServer_Authenticate_RegistryOutsideTheStore(T *testing.T) {
	T.Parallel()

	T.Run("a token authenticates", func(t *testing.T) {
		t.Parallel()

		h := newStoreHarness(t, newRegistryStore())
		reg := h.registerConfidential()
		tokens := h.exchange(reg)

		access, err := h.server.Authenticate(t.Context(), tokens.AccessToken)
		must.NoError(t, err)
		test.EqOp(t, reg.ClientID, access.ClientID)
	})

	// Neither of these touches the token: no family is revoked and no sweep runs,
	// so the registration is the only thing that can refuse it.
	T.Run("a withdrawn client's token stops authenticating", func(t *testing.T) {
		t.Parallel()

		store := newRegistryStore()
		h := newStoreHarness(t, store)
		reg := h.registerConfidential()
		tokens := h.exchange(reg)

		store.mu.Lock()
		delete(store.clients, reg.ClientID)
		store.mu.Unlock()

		access, err := h.server.Authenticate(t.Context(), tokens.AccessToken)
		test.ErrorIs(t, err, oauth2server.ErrExpired)
		test.Nil(t, access)
	})

	T.Run("a lapsed client's token stops authenticating", func(t *testing.T) {
		t.Parallel()

		store := newRegistryStore()
		h := newStoreHarness(t, store)
		reg := h.registerConfidential()
		tokens := h.exchange(reg)

		store.mu.Lock()
		store.clients[reg.ClientID].ExpiresAt = time.Now().Add(-time.Minute)
		store.mu.Unlock()

		access, err := h.server.Authenticate(t.Context(), tokens.AccessToken)
		test.ErrorIs(t, err, oauth2server.ErrExpired)
		test.Nil(t, access)
	})
}
