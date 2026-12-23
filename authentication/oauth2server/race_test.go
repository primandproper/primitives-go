package oauth2server_test

import (
	"context"
	"encoding/json"
	"net/http"
	"net/http/httptest"
	"net/url"
	"strings"
	"sync"
	"sync/atomic"
	"testing"

	"github.com/primandproper/primitives-go/v3/authentication/oauth2server"
	"github.com/primandproper/primitives-go/v3/authentication/oauth2server/memory"

	"github.com/shoenig/test"
	"github.com/shoenig/test/must"
)

// racingStore fires a request from inside the first composite it runs, at the
// instant the old consume-then-create sequence had its gap: the presented
// credential consumed, its successors not yet written.
//
// The request runs on its own goroutine and the composite does not wait for
// it, because the composite is what it is racing — a store that serializes the
// two has to be free to make the request wait for the lock. done is closed once
// it has answered.
type racingStore struct {
	oauth2server.Store

	// race is atomic because it is set by the test's goroutine and read by the
	// httptest server's, with nothing but a socket between them.
	race atomic.Pointer[func()]
	done chan struct{}
	once sync.Once
}

func newRacingStore() *racingStore {
	return &racingStore{Store: memory.NewStore(), done: make(chan struct{})}
}

// racing arms the store: the next composite it runs fires race.
func (s *racingStore) racing(race func()) {
	s.race.Store(&race)
}

// fire starts the racing request, once, if the store is armed.
func (s *racingStore) fire() {
	race := s.race.Load()
	if race == nil {
		return
	}

	s.once.Do(func() {
		go func() {
			defer close(s.done)

			(*race)()
		}()
	})
}

func (s *racingStore) RotateRefreshToken(
	ctx context.Context,
	tokenHash string,
	issue func(*oauth2server.RefreshToken) (*oauth2server.AccessToken, *oauth2server.RefreshToken, error),
) (*oauth2server.RefreshToken, error) {
	return s.Store.RotateRefreshToken(ctx, tokenHash,
		func(token *oauth2server.RefreshToken) (*oauth2server.AccessToken, *oauth2server.RefreshToken, error) {
			s.fire()

			return issue(token)
		})
}

func (s *racingStore) RedeemAuthorizationCode(
	ctx context.Context,
	codeHash string,
	issue func(*oauth2server.AuthorizationCode) (*oauth2server.AccessToken, *oauth2server.RefreshToken, error),
) (*oauth2server.AuthorizationCode, error) {
	return s.Store.RedeemAuthorizationCode(ctx, codeHash,
		func(code *oauth2server.AuthorizationCode) (*oauth2server.AccessToken, *oauth2server.RefreshToken, error) {
			s.fire()

			return issue(code)
		})
}

// rawToken posts a token request straight to the handler, for the racing
// goroutine: the harness's helpers fail the test through must, which is not
// allowed off the test's own goroutine.
func rawToken(h http.Handler, form url.Values) (status int, errorCode string) {
	req := httptest.NewRequestWithContext(context.Background(), http.MethodPost,
		oauth2server.PathToken, strings.NewReader(form.Encode()))
	req.Header.Set("Content-Type", formContentType)

	rec := httptest.NewRecorder()
	h.ServeHTTP(rec, req)

	var body struct {
		Error string `json:"error"`
	}

	_ = json.Unmarshal(rec.Body.Bytes(), &body)

	return rec.Code, body.Error
}

// The reproduction from #109, kept. A replay arriving while a grant is in
// flight used to leave whoever won holding a live pair in a family reuse
// detection reported revoking.
func TestToken_ReplayRacingAGrant(T *testing.T) {
	T.Parallel()

	T.Run("a refresh replay racing the rotation leaves nothing the winner holds alive", func(t *testing.T) {
		t.Parallel()

		store := newRacingStore()
		h := newStoreHarness(t, store)

		reg := h.registerConfidential()
		tokens := h.exchange(reg)

		form := func() url.Values {
			return url.Values{
				"grant_type":    {oauth2server.GrantTypeRefreshToken},
				"client_id":     {reg.ClientID},
				"client_secret": {reg.ClientSecret},
				"refresh_token": {tokens.RefreshToken},
			}
		}

		var (
			replayStatus int
			replayError  string
		)

		store.racing(func() { replayStatus, replayError = rawToken(h.server.Handler(), form()) })

		winner := h.token(reg.ClientID, reg.ClientSecret, form())
		<-store.done

		// One of the two won and the other is the replay. Which is which is the
		// store's to decide, and nothing below depends on it.
		must.EqOp(t, http.StatusOK, winner.status)
		must.EqOp(t, http.StatusBadRequest, replayStatus)
		must.EqOp(t, oauth2server.ErrorCodeInvalidGrant, replayError)

		// The replay revoked the family, and the revocation reached what the
		// winner was issued — the access token does not authenticate...
		_, err := h.server.Authenticate(t.Context(), winner.AccessToken)
		test.ErrorIs(t, err, oauth2server.ErrNotFound)

		// ...and the refresh token does not rotate.
		next := h.token(reg.ClientID, reg.ClientSecret, url.Values{
			"grant_type":    {oauth2server.GrantTypeRefreshToken},
			"refresh_token": {winner.RefreshToken},
		})
		test.EqOp(t, http.StatusBadRequest, next.status)
		test.EqOp(t, oauth2server.ErrorCodeInvalidGrant, next.Error)
	})

	T.Run("a code replay racing the redemption leaves nothing the winner holds alive", func(t *testing.T) {
		t.Parallel()

		store := newRacingStore()
		h := newStoreHarness(t, store)

		reg := h.registerConfidential()
		code := h.codeFrom(h.authorize(authorizeParams(reg.ClientID), login()))

		form := url.Values{
			"grant_type":    {oauth2server.GrantTypeAuthorizationCode},
			"client_id":     {reg.ClientID},
			"client_secret": {reg.ClientSecret},
			"code":          {code},
			"redirect_uri":  {testRedirectURI},
			"code_verifier": {testVerifier},
		}

		var (
			replayStatus int
			replayError  string
		)

		store.racing(func() { replayStatus, replayError = rawToken(h.server.Handler(), form) })

		winner := h.redeem(reg, code)
		<-store.done

		must.EqOp(t, http.StatusOK, winner.status)
		must.EqOp(t, http.StatusBadRequest, replayStatus)
		must.EqOp(t, oauth2server.ErrorCodeInvalidGrant, replayError)

		_, err := h.server.Authenticate(t.Context(), winner.AccessToken)
		test.ErrorIs(t, err, oauth2server.ErrNotFound)

		next := h.token(reg.ClientID, reg.ClientSecret, url.Values{
			"grant_type":    {oauth2server.GrantTypeRefreshToken},
			"refresh_token": {winner.RefreshToken},
		})
		test.EqOp(t, http.StatusBadRequest, next.status)
		test.EqOp(t, oauth2server.ErrorCodeInvalidGrant, next.Error)
	})
}
