package oauth2server_test

import (
	"context"
	"sync"
	"time"

	"github.com/primandproper/primitives-go/v3/authentication/oauth2server"
	"github.com/primandproper/primitives-go/v3/authentication/oauth2server/memory"
	platformerrors "github.com/primandproper/primitives-go/v3/errors"
)

// errStoreDown is what a broken store returns here. It is deliberately none of
// this package's sentinels: every handler below has a branch for ErrNotFound and
// a branch for everything else, and this exercises the second one.
var errStoreDown = platformerrors.New("the database is on fire")

// storeMethod names one Store method, or one step inside a composite, so a test
// naming a fault cannot misspell it.
type storeMethod string

const (
	methodCreateClient      storeMethod = "CreateClient"
	methodGetClient         storeMethod = "GetClient"
	methodDeleteClient      storeMethod = "DeleteClient"
	methodCreateCode        storeMethod = "CreateAuthorizationCode"
	methodRedeemCode        storeMethod = "RedeemAuthorizationCode"
	methodGetAccessToken    storeMethod = "GetAccessToken"
	methodRevokeAccessToken storeMethod = "RevokeAccessToken"
	methodRotateRefresh     storeMethod = "RotateRefreshToken"
	methodGetRefreshToken   storeMethod = "GetRefreshToken"
	methodRevokeFamily      storeMethod = "RevokeFamily"

	// methodRedeemCodeWrite and methodRotateRefreshWrite break the write a
	// composite makes after its issue function has answered: the store blip
	// between the consume and the create, which is the failure the composites
	// exist to make recoverable. The composite runs, the server's checks pass,
	// the pair is minted, and then the store fails — so whatever the
	// implementation does on a failed transaction is what the client sees.
	methodRedeemCodeWrite    storeMethod = "RedeemAuthorizationCode.write"
	methodRotateRefreshWrite storeMethod = "RotateRefreshToken.write"
)

// fault is one broken method: what it fails with, and whether it heals after
// failing once.
type fault struct {
	err  error
	once bool
}

// faultStore is a working store with one or more methods broken on demand.
//
// A store that fails from the first call cannot get a test as far as the branch
// worth reading — most of these paths are reached only after a registration, an
// authorization, and a redemption have all succeeded. So the faults are declared
// mid-flow, under a mutex: the httptest server reads them from its own
// goroutines.
type faultStore struct {
	oauth2server.Store

	faults map[storeMethod]fault

	mu sync.Mutex
}

var _ oauth2server.Store = (*faultStore)(nil)

// newFaultStore wraps a working memory store.
func newFaultStore() *faultStore {
	return &faultStore{Store: memory.NewStore(), faults: map[storeMethod]fault{}}
}

// breaks makes one method fail from here on.
func (f *faultStore) breaks(method storeMethod, err error) {
	f.mu.Lock()
	defer f.mu.Unlock()

	f.faults[method] = fault{err: err}
}

// breaksOnce makes one method fail the next time it is called, and work after
// that: a blip rather than an outage.
func (f *faultStore) breaksOnce(method storeMethod, err error) {
	f.mu.Lock()
	defer f.mu.Unlock()

	f.faults[method] = fault{err: err, once: true}
}

// heals makes one method work again, for the cases that need a second call to
// succeed after the first has failed.
func (f *faultStore) heals(method storeMethod) {
	f.mu.Lock()
	defer f.mu.Unlock()

	delete(f.faults, method)
}

// fault reports what a method should fail with, if anything, spending a
// one-shot fault as it does.
func (f *faultStore) fault(method storeMethod) error {
	f.mu.Lock()
	defer f.mu.Unlock()

	broken, ok := f.faults[method]
	if !ok {
		return nil
	}

	if broken.once {
		delete(f.faults, method)
	}

	return broken.err
}

func (f *faultStore) CreateClient(ctx context.Context, client *oauth2server.Client) error {
	if err := f.fault(methodCreateClient); err != nil {
		return err
	}

	return f.Store.CreateClient(ctx, client)
}

func (f *faultStore) GetClient(ctx context.Context, clientID string) (*oauth2server.Client, error) {
	if err := f.fault(methodGetClient); err != nil {
		return nil, err
	}

	return f.Store.GetClient(ctx, clientID)
}

func (f *faultStore) DeleteClient(ctx context.Context, clientID string) error {
	if err := f.fault(methodDeleteClient); err != nil {
		return err
	}

	return f.Store.DeleteClient(ctx, clientID)
}

func (f *faultStore) CreateAuthorizationCode(ctx context.Context, code *oauth2server.AuthorizationCode) error {
	if err := f.fault(methodCreateCode); err != nil {
		return err
	}

	return f.Store.CreateAuthorizationCode(ctx, code)
}

func (f *faultStore) RedeemAuthorizationCode(
	ctx context.Context,
	codeHash string,
	issue func(*oauth2server.AuthorizationCode) (*oauth2server.AccessToken, *oauth2server.RefreshToken, error),
) (*oauth2server.AuthorizationCode, error) {
	if err := f.fault(methodRedeemCode); err != nil {
		return nil, err
	}

	return f.Store.RedeemAuthorizationCode(ctx, codeHash,
		func(code *oauth2server.AuthorizationCode) (*oauth2server.AccessToken, *oauth2server.RefreshToken, error) {
			access, refresh, err := issue(code)
			if err != nil {
				return nil, nil, err
			}

			if err = f.fault(methodRedeemCodeWrite); err != nil {
				return nil, nil, err
			}

			return access, refresh, nil
		})
}

func (f *faultStore) GetAccessToken(ctx context.Context, lookup oauth2server.AccessTokenLookup) (*oauth2server.AccessToken, error) {
	if err := f.fault(methodGetAccessToken); err != nil {
		return nil, err
	}

	return f.Store.GetAccessToken(ctx, lookup)
}

func (f *faultStore) RevokeAccessToken(ctx context.Context, hash string) error {
	if err := f.fault(methodRevokeAccessToken); err != nil {
		return err
	}

	return f.Store.RevokeAccessToken(ctx, hash)
}

func (f *faultStore) RotateRefreshToken(
	ctx context.Context,
	tokenHash string,
	issue func(*oauth2server.RefreshToken) (*oauth2server.AccessToken, *oauth2server.RefreshToken, error),
) (*oauth2server.RefreshToken, error) {
	if err := f.fault(methodRotateRefresh); err != nil {
		return nil, err
	}

	return f.Store.RotateRefreshToken(ctx, tokenHash,
		func(token *oauth2server.RefreshToken) (*oauth2server.AccessToken, *oauth2server.RefreshToken, error) {
			access, refresh, err := issue(token)
			if err != nil {
				return nil, nil, err
			}

			if err = f.fault(methodRotateRefreshWrite); err != nil {
				return nil, nil, err
			}

			return access, refresh, nil
		})
}

func (f *faultStore) GetRefreshToken(ctx context.Context, hash string) (*oauth2server.RefreshToken, error) {
	if err := f.fault(methodGetRefreshToken); err != nil {
		return nil, err
	}

	return f.Store.GetRefreshToken(ctx, hash)
}

func (f *faultStore) RevokeFamily(ctx context.Context, familyID string, until time.Time) (int64, error) {
	if err := f.fault(methodRevokeFamily); err != nil {
		return 0, err
	}

	return f.Store.RevokeFamily(ctx, familyID, until)
}
