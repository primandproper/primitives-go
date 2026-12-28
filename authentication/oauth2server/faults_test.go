package oauth2server_test

import (
	stderrors "errors"
	"net/http"
	"net/url"
	"testing"

	"github.com/primandproper/primitives-go/v3/authentication/oauth2server"
	"github.com/primandproper/primitives-go/v3/observability/logging"

	"github.com/shoenig/test"
	"github.com/shoenig/test/must"
)

// What a broken store does to each endpoint.
//
// Every one of these paths is the "and something else went wrong" branch beside
// a sentinel the protocol has an answer for — ErrNotFound at /token is an
// invalid_grant, ErrNotFound at /revoke is a 200 — and getting the two confused
// is how a database outage turns into an account enumeration oracle or into a
// 200 that revoked nothing.
func TestServer_StoreFailures(T *testing.T) {
	T.Parallel()

	T.Run("an unreadable registration is answered in the browser, not redirected", func(t *testing.T) {
		t.Parallel()

		faults := newFaultStore()
		h := newStoreHarness(t, faults)

		reg := h.registerConfidential()
		faults.breaks(methodGetClient, errStoreDown)

		res := h.get(oauth2server.PathAuthorize + "?" + authorizeParams(reg.ClientID).Encode())

		// Not a redirect: until the client registration has been read there is
		// nothing to say the redirect_uri belongs to anybody, so a broken store
		// must not become a redirect to an attacker-supplied address.
		test.EqOp(t, http.StatusInternalServerError, res.StatusCode)
		test.StrContains(t, readBody(t, res), oauth2server.ErrorCodeServerError)
	})

	T.Run("a code that cannot be stored reaches the client as server_error", func(t *testing.T) {
		t.Parallel()

		faults := newFaultStore()
		h := newStoreHarness(t, faults)

		reg := h.registerConfidential()
		faults.breaks(methodCreateCode, errStoreDown)

		errorCode, state := h.redirectError(h.authorize(authorizeParams(reg.ClientID), login()))

		// Redirected, unlike the case above: by this point the redirect URI has
		// been matched against the registration, so the client is entitled to
		// hear that its flow failed — and to match the answer to its own
		// pending request.
		test.EqOp(t, oauth2server.ErrorCodeServerError, errorCode)
		test.EqOp(t, "opaque-state", state)
	})

	T.Run("/token cannot authenticate a client it cannot read", func(t *testing.T) {
		t.Parallel()

		faults := newFaultStore()
		h := newStoreHarness(t, faults)

		reg := h.registerConfidential()
		faults.breaks(methodGetClient, errStoreDown)

		out := h.token(reg.ClientID, reg.ClientSecret, url.Values{
			"grant_type": {oauth2server.GrantTypeAuthorizationCode},
			"code":       {"whatever"},
		})

		// A 500 rather than the 401 an unknown client gets. The client did not
		// fail to authenticate; this server failed to check, and answering 401
		// would tell a client to go and get new credentials it does not need.
		test.EqOp(t, http.StatusInternalServerError, out.status)
		test.EqOp(t, oauth2server.ErrorCodeServerError, out.Error)
	})

	T.Run("a redemption that fails for no protocol reason is a server error", func(t *testing.T) {
		t.Parallel()

		faults := newFaultStore()
		h := newStoreHarness(t, faults)

		reg := h.registerConfidential()
		code := h.codeFrom(h.authorize(authorizeParams(reg.ClientID), login()))

		faults.breaks(methodRedeemCode, errStoreDown)

		out := h.token(reg.ClientID, reg.ClientSecret, url.Values{
			"grant_type":    {oauth2server.GrantTypeAuthorizationCode},
			"code":          {code},
			"redirect_uri":  {testRedirectURI},
			"code_verifier": {testVerifier},
		})

		// Distinct from invalid_grant, which is what a client acts on by
		// starting a new authorization. A client told invalid_grant here would
		// send the human back through the login form to redeem a code that was
		// never spent.
		test.EqOp(t, http.StatusInternalServerError, out.status)
		test.EqOp(t, oauth2server.ErrorCodeServerError, out.Error)
	})

	T.Run("a token pair that cannot be stored is refused rather than half issued", func(t *testing.T) {
		t.Parallel()

		faults := newFaultStore()
		h := newStoreHarness(t, faults)

		reg := h.registerConfidential()
		code := h.codeFrom(h.authorize(authorizeParams(reg.ClientID), login()))

		faults.breaks(methodRedeemCodeWrite, errStoreDown)

		out := h.redeem(reg, code)
		test.EqOp(t, http.StatusInternalServerError, out.status)
		test.EqOp(t, oauth2server.ErrorCodeServerError, out.Error)
		test.EqOp(t, "", out.AccessToken)
		test.EqOp(t, "", out.RefreshToken)
	})

	T.Run("a rotation that fails for no protocol reason is a server error", func(t *testing.T) {
		t.Parallel()

		faults := newFaultStore()
		h := newStoreHarness(t, faults)

		reg := h.registerConfidential()
		tokens := h.exchange(reg)

		faults.breaks(methodRotateRefresh, errStoreDown)

		out := h.token(reg.ClientID, reg.ClientSecret, url.Values{
			"grant_type":    {oauth2server.GrantTypeRefreshToken},
			"refresh_token": {tokens.RefreshToken},
		})

		test.EqOp(t, http.StatusInternalServerError, out.status)
		test.EqOp(t, oauth2server.ErrorCodeServerError, out.Error)
	})

	T.Run("a rotation whose new tokens cannot be stored is a server error", func(t *testing.T) {
		t.Parallel()

		faults := newFaultStore()
		h := newStoreHarness(t, faults)

		reg := h.registerConfidential()
		tokens := h.exchange(reg)

		faults.breaks(methodRotateRefreshWrite, errStoreDown)

		// A 500, and one the client can act on the ordinary way: the consume
		// and the write are one operation, so the refresh token it presented
		// is still unspent and a retry is a rotation rather than a replay.
		// TestServer_StoreBlips is the retry.
		out := h.token(reg.ClientID, reg.ClientSecret, url.Values{
			"grant_type":    {oauth2server.GrantTypeRefreshToken},
			"refresh_token": {tokens.RefreshToken},
		})

		test.EqOp(t, http.StatusInternalServerError, out.status)
		test.EqOp(t, oauth2server.ErrorCodeServerError, out.Error)
	})

	T.Run("a family that cannot be revoked still refuses the replay", func(t *testing.T) {
		t.Parallel()

		faults := newFaultStore()
		h := newStoreHarness(t, faults)

		reg := h.registerConfidential()
		tokens := h.exchange(reg)

		refresh := url.Values{
			"grant_type":    {oauth2server.GrantTypeRefreshToken},
			"refresh_token": {tokens.RefreshToken},
		}

		must.EqOp(t, http.StatusOK, h.token(reg.ClientID, reg.ClientSecret, refresh).status)

		faults.breaks(methodRevokeFamily, errStoreDown)

		// The revocation is best effort and the refusal is not. A store that
		// cannot revoke leaves a family live that should not be — which is
		// worth a recorded error and not worth turning this into a 500 the
		// client would retry with the same replayed token.
		out := h.token(reg.ClientID, reg.ClientSecret, refresh)
		test.EqOp(t, http.StatusBadRequest, out.status)
		test.EqOp(t, oauth2server.ErrorCodeInvalidGrant, out.Error)
	})

	T.Run("a replayed code whose family cannot be revoked is still refused", func(t *testing.T) {
		t.Parallel()

		faults := newFaultStore()
		h := newStoreHarness(t, faults)

		reg := h.registerConfidential()
		code := h.codeFrom(h.authorize(authorizeParams(reg.ClientID), login()))

		must.EqOp(t, http.StatusOK, h.redeem(reg, code).status)

		faults.breaks(methodRevokeFamily, errStoreDown)

		// Best effort here for the same reason it is on the refresh path: the
		// replay is refused either way, and a 500 is an invitation to retry
		// with the same spent code.
		out := h.redeem(reg, code)
		test.EqOp(t, http.StatusBadRequest, out.status)
		test.EqOp(t, oauth2server.ErrorCodeInvalidGrant, out.Error)
	})

	T.Run("/register answers 500 when the registration cannot be stored", func(t *testing.T) {
		t.Parallel()

		faults := newFaultStore()
		h := newStoreHarness(t, faults)

		faults.breaks(methodCreateClient, errStoreDown)

		reg := h.register(map[string]any{"redirect_uris": []string{testRedirectURI}})
		test.EqOp(t, http.StatusInternalServerError, reg.status)
		test.EqOp(t, "", reg.ClientID)
	})

	T.Run("Authenticate reports a broken store rather than an unknown token", func(t *testing.T) {
		t.Parallel()

		faults := newFaultStore()
		h := newStoreHarness(t, faults)

		reg := h.registerConfidential()
		tokens := h.exchange(reg)

		faults.breaks(methodGetAccessToken, errStoreDown)

		got, err := h.server.Authenticate(t.Context(), tokens.AccessToken)
		test.Nil(t, got)
		must.Error(t, err)

		// A resource server branching on ErrNotFound would answer 401 and send
		// a live session back through a login it does not need.
		test.False(t, stderrors.Is(err, oauth2server.ErrNotFound))
	})

	T.Run("Authenticate reports a registration it could not read rather than an unknown token", func(t *testing.T) {
		t.Parallel()

		faults := newFaultStore()
		h := newStoreHarness(t, faults)
		tokens := h.exchange(h.registerConfidential())

		faults.breaks(methodGetClient, errStoreDown)

		got, err := h.server.Authenticate(t.Context(), tokens.AccessToken)
		test.Nil(t, got)
		test.ErrorIs(t, err, errStoreDown)
		test.False(t, stderrors.Is(err, oauth2server.ErrNotFound))
	})
}

// A store that fails once, between the consume and the create. Before the
// composites this signed the user out: the retry presented a credential the
// failed request had already spent, which is a replay, and the family went.
func TestServer_StoreBlips(T *testing.T) {
	T.Parallel()

	T.Run("a rotation that fails once can be retried, and the session survives", func(t *testing.T) {
		t.Parallel()

		faults := newFaultStore()
		h := newStoreHarness(t, faults)

		reg := h.registerConfidential()
		tokens := h.exchange(reg)

		refresh := func() *tokenResponse {
			return h.token(reg.ClientID, reg.ClientSecret, url.Values{
				"grant_type":    {oauth2server.GrantTypeRefreshToken},
				"refresh_token": {tokens.RefreshToken},
			})
		}

		faults.breaksOnce(methodRotateRefreshWrite, errStoreDown)

		failed := refresh()
		must.EqOp(t, http.StatusInternalServerError, failed.status)
		must.EqOp(t, oauth2server.ErrorCodeServerError, failed.Error)

		// The same refresh token, presented again, as a client told 500 does.
		retried := refresh()
		must.EqOp(t, http.StatusOK, retried.status)
		test.NotEq(t, "", retried.AccessToken)
		test.NotEq(t, tokens.RefreshToken, retried.RefreshToken)

		// And the family was not revoked: the access token minted before the
		// blip still authenticates, and the one the retry rotated to rotates
		// in turn.
		_, err := h.server.Authenticate(t.Context(), tokens.AccessToken)
		test.NoError(t, err)

		_, err = h.server.Authenticate(t.Context(), retried.AccessToken)
		test.NoError(t, err)

		next := h.token(reg.ClientID, reg.ClientSecret, url.Values{
			"grant_type":    {oauth2server.GrantTypeRefreshToken},
			"refresh_token": {retried.RefreshToken},
		})
		test.EqOp(t, http.StatusOK, next.status)
	})

	T.Run("a code redemption that fails once can be retried, and the session survives", func(t *testing.T) {
		t.Parallel()

		faults := newFaultStore()
		h := newStoreHarness(t, faults)

		reg := h.registerConfidential()
		code := h.codeFrom(h.authorize(authorizeParams(reg.ClientID), login()))

		faults.breaksOnce(methodRedeemCodeWrite, errStoreDown)

		failed := h.redeem(reg, code)
		must.EqOp(t, http.StatusInternalServerError, failed.status)
		must.EqOp(t, oauth2server.ErrorCodeServerError, failed.Error)

		// The retry is a redemption, not a replay: the code was not spent by
		// the request that could not store what it minted.
		retried := h.redeem(reg, code)
		must.EqOp(t, http.StatusOK, retried.status)

		// And nothing revoked the family the code names, so the pair the retry
		// minted is a working session.
		_, err := h.server.Authenticate(t.Context(), retried.AccessToken)
		test.NoError(t, err)

		next := h.token(reg.ClientID, reg.ClientSecret, url.Values{
			"grant_type":    {oauth2server.GrantTypeRefreshToken},
			"refresh_token": {retried.RefreshToken},
		})
		test.EqOp(t, http.StatusOK, next.status)
	})

	T.Run("a deletion the store cannot make is reported, not swallowed", func(t *testing.T) {
		t.Parallel()

		faults := newFaultStore()
		h := newStoreHarness(t, faults)

		reg := h.registerConfidential()
		faults.breaks(methodDeleteClient, errStoreDown)

		// A failed deletion is an error for the same reason a failed /revoke is: a
		// deployment told a client is gone when it is not has every session it
		// issued still live.
		test.ErrorIs(t, h.server.DeleteClient(t.Context(), reg.ClientID), errStoreDown)
	})
}

// A /revoke the store could not make is a 503, per RFC 7009 §2.2.1: "the client
// must assume the token still exists and may retry after a reasonable delay". A
// 200 would have the client discard a token that still works. The 503 is no
// oracle for whether a token exists, because the outage does not depend on the
// token presented.
func TestServer_RevokeStoreFailures(T *testing.T) {
	T.Parallel()

	const (
		accessToken  = "access_token"
		refreshToken = "refresh_token"
	)

	for name, tc := range map[string]struct {
		present string
		hint    string
		broken  []storeMethod
	}{
		"client registration read":                      {present: refreshToken, hint: refreshToken, broken: []storeMethod{methodGetClient}},
		"refresh token read":                            {present: refreshToken, hint: refreshToken, broken: []storeMethod{methodGetRefreshToken}},
		"refresh token read after an access token miss": {present: refreshToken, broken: []storeMethod{methodGetRefreshToken}},
		"access token read":                             {present: accessToken, broken: []storeMethod{methodGetAccessToken}},
		"both reads":                                    {present: accessToken, broken: []storeMethod{methodGetAccessToken, methodGetRefreshToken}},
		"family revocation":                             {present: refreshToken, hint: refreshToken, broken: []storeMethod{methodRevokeFamily}},
		"access token revocation":                       {present: accessToken, broken: []storeMethod{methodRevokeAccessToken}},
	} {
		T.Run(name, func(t *testing.T) {
			t.Parallel()

			faults := newFaultStore()
			h, logger, spans := newObservedHarness(t, faults)

			reg := h.registerConfidential()
			tokens := h.exchange(reg)

			presented := tokens.AccessToken
			if tc.present == refreshToken {
				presented = tokens.RefreshToken
			}

			for _, method := range tc.broken {
				faults.breaks(method, errStoreDown)
			}

			res := h.revokeResponse(reg.ClientID, reg.ClientSecret, presented, tc.hint)
			must.EqOp(t, http.StatusServiceUnavailable, res.StatusCode)
			test.EqOp(t, "5", res.Header.Get("Retry-After"))
			test.EqOp(t, "no-store", res.Header.Get("Cache-Control"))
			test.EqOp(t, "", readBody(t, res))

			errored := logger.at(logging.ErrorLevel)
			must.SliceNotEmpty(t, errored)
			test.ErrorIs(t, errored[0].err, errStoreDown)
			test.SliceNotEmpty(t, spans.errored())

			for _, method := range tc.broken {
				faults.heals(method)
			}

			// The response told the truth: whichever token was presented, it
			// is still live.
			_, err := h.server.Authenticate(t.Context(), tokens.AccessToken)
			must.NoError(t, err)

			_, err = faults.GetRefreshToken(t.Context(), oauth2server.Hash(tokens.RefreshToken))
			must.NoError(t, err)

			// And the retry it asked for works.
			res = h.revokeResponse(reg.ClientID, reg.ClientSecret, presented, tc.hint)
			must.EqOp(t, http.StatusOK, res.StatusCode)
			test.EqOp(t, "", res.Header.Get("Retry-After"))

			_, err = h.server.Authenticate(t.Context(), tokens.AccessToken)
			test.ErrorIs(t, err, oauth2server.ErrNotFound)

			if tc.present == refreshToken {
				_, err = faults.GetRefreshToken(t.Context(), oauth2server.Hash(tokens.RefreshToken))
				test.ErrorIs(t, err, oauth2server.ErrNotFound)
			}
		})
	}

	T.Run("a failed lookup does not matter once the other one revokes the token", func(t *testing.T) {
		t.Parallel()

		faults := newFaultStore()
		h := newStoreHarness(t, faults)

		reg := h.registerConfidential()
		tokens := h.exchange(reg)

		faults.breaks(methodGetAccessToken, errStoreDown)

		// No hint, so the access token lookup runs first and fails.
		test.EqOp(t, http.StatusOK, h.revoke(reg.ClientID, reg.ClientSecret, tokens.RefreshToken, ""))

		faults.heals(methodGetAccessToken)

		_, err := h.server.Authenticate(t.Context(), tokens.AccessToken)
		test.ErrorIs(t, err, oauth2server.ErrNotFound)
	})

	T.Run("a record gone by the time it is written is a 200", func(t *testing.T) {
		t.Parallel()

		faults := newFaultStore()
		h := newStoreHarness(t, faults)

		reg := h.registerConfidential()
		tokens := h.exchange(reg)

		faults.breaks(methodRevokeAccessToken, oauth2server.ErrNotFound)
		faults.breaks(methodRevokeFamily, oauth2server.ErrNotFound)

		test.EqOp(t, http.StatusOK, h.revoke(reg.ClientID, reg.ClientSecret, tokens.AccessToken, accessToken))
		test.EqOp(t, http.StatusOK, h.revoke(reg.ClientID, reg.ClientSecret, tokens.RefreshToken, refreshToken))
	})

	T.Run("tokens there is nothing to revoke for are all the same empty 200", func(t *testing.T) {
		t.Parallel()

		h := newStoreHarness(t, newFaultStore())

		reg, other := h.registerConfidential(), h.registerConfidential()
		revoked, foreign := h.exchange(reg), h.exchange(other)

		must.EqOp(t, http.StatusOK, h.revoke(reg.ClientID, reg.ClientSecret, revoked.RefreshToken, refreshToken))

		for _, token := range []string{
			"not-a-token",
			revoked.AccessToken, revoked.RefreshToken,
			foreign.AccessToken, foreign.RefreshToken,
		} {
			for _, hint := range []string{"", accessToken, refreshToken} {
				res := h.revokeResponse(reg.ClientID, reg.ClientSecret, token, hint)
				test.EqOp(t, http.StatusOK, res.StatusCode)
				test.EqOp(t, "", res.Header.Get("Retry-After"))
				test.EqOp(t, "", readBody(t, res))
			}
		}
	})
}

// The severity split, which is the one thing about these refusals that has no
// visible effect on the response.
func TestServer_RefusalSeverity(T *testing.T) {
	T.Parallel()

	T.Run("a client's own mistake is not recorded as a fault", func(t *testing.T) {
		t.Parallel()

		h, logger, spans := newObservedHarness(t, newFaultStore())

		// An unknown client_id: a 400, and entirely the caller's doing.
		res := h.get(oauth2server.PathAuthorize + "?" + authorizeParams("client_nobody_registered").Encode())
		must.EqOp(t, http.StatusBadRequest, res.StatusCode)

		test.SliceEmpty(t, logger.at(logging.ErrorLevel))
		test.SliceEmpty(t, spans.errored())
		test.SliceNotEmpty(t, logger.at(logging.InfoLevel))
	})

	T.Run("a broken store is", func(t *testing.T) {
		t.Parallel()

		faults := newFaultStore()
		h, logger, spans := newObservedHarness(t, faults)

		reg := h.registerConfidential()
		faults.breaks(methodGetClient, errStoreDown)

		res := h.get(oauth2server.PathAuthorize + "?" + authorizeParams(reg.ClientID).Encode())
		must.EqOp(t, http.StatusInternalServerError, res.StatusCode)

		// Both pillars, because the two are read by different people: the span
		// is what an operator finds while looking at a slow endpoint, and the
		// line is what a log-based alert fires on.
		errors := logger.at(logging.ErrorLevel)
		must.SliceNotEmpty(t, errors)
		test.StrContains(t, errors[0].err.Error(), oauth2server.ErrorCodeServerError)
		test.SliceNotEmpty(t, spans.errored())
	})
}
