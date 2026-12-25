package oauth2server_test

import (
	"net/http"
	"net/url"
	"sync"
	"testing"
	"time"

	"github.com/primandproper/primitives-go/v3/authentication/oauth2server"
	"github.com/primandproper/primitives-go/v3/authentication/oauth2server/memory"
	"github.com/primandproper/primitives-go/v3/clock"
	clockmock "github.com/primandproper/primitives-go/v3/clock/mock"

	"github.com/shoenig/test"
	"github.com/shoenig/test/must"
)

// testEpoch is where the steppable clock starts. A fixed instant rather than
// time.Now, so what a case proves does not depend on when it ran.
var testEpoch = time.Date(2026, time.August, 15, 12, 0, 0, 0, time.UTC)

// steppableClock is a clock a test moves by hand.
//
// Only Now is implemented, which is the whole of what a Server reads: nothing
// here sleeps or ticks. A store's sweeper does, and the cases below do not start
// one.
type steppableClock struct {
	now time.Time
	mu  sync.Mutex
}

func newSteppableClock() *steppableClock {
	return &steppableClock{now: testEpoch}
}

func (c *steppableClock) advance(d time.Duration) {
	c.mu.Lock()
	defer c.mu.Unlock()

	c.now = c.now.Add(d)
}

// clk renders this as the interface the options take. The httptest server reads
// it from its own goroutines, so the read goes through the mutex too.
func (c *steppableClock) clk() clock.Clock {
	return &clockmock.ClockMock{
		NowFunc: func() time.Time {
			c.mu.Lock()
			defer c.mu.Unlock()

			return c.now
		},
	}
}

// newTimedHarness builds a server and its store over one clock a test can move,
// so an expiry can be reached without waiting for it.
func newTimedHarness(t *testing.T, opts ...oauth2server.Option) (*harness, *steppableClock) {
	t.Helper()

	c := newSteppableClock()

	store := memory.NewStore(memory.WithClock(c.clk()))

	return newStoreHarness(t, store, append([]oauth2server.Option{oauth2server.WithClock(c.clk())}, opts...)...), c
}

// The four lifetimes, proved by moving the clock rather than by reading the
// constants back — which is the only way a test can tell a configured lifetime
// from a defaulted one.
func TestServer_Lifetimes(T *testing.T) {
	T.Parallel()

	T.Run("a configured code lifetime is what expires the code", func(t *testing.T) {
		t.Parallel()

		h, clk := newTimedHarness(t, oauth2server.WithAuthorizationCodeTTL(30*time.Second))

		reg := h.registerConfidential()
		code := h.codeFrom(h.authorize(authorizeParams(reg.ClientID), login()))

		clk.advance(31 * time.Second)

		out := h.redeem(reg, code)
		test.EqOp(t, http.StatusBadRequest, out.status)
		test.EqOp(t, oauth2server.ErrorCodeInvalidGrant, out.Error)
	})

	T.Run("a zero code lifetime is an unset field, not an expired code", func(t *testing.T) {
		t.Parallel()

		h, clk := newTimedHarness(t, oauth2server.WithAuthorizationCodeTTL(0))

		reg := h.registerConfidential()
		code := h.codeFrom(h.authorize(authorizeParams(reg.ClientID), login()))

		// Well past a configured thirty seconds and well inside the default
		// minute: a zero that reached codeTTL would already have expired this.
		clk.advance(45 * time.Second)
		must.EqOp(t, http.StatusOK, h.redeem(reg, code).status)
	})

	T.Run("the default code lifetime is a minute", func(t *testing.T) {
		t.Parallel()

		h, clk := newTimedHarness(t)

		reg := h.registerConfidential()
		code := h.codeFrom(h.authorize(authorizeParams(reg.ClientID), login()))

		clk.advance(oauth2server.DefaultAuthorizationCodeTTL + time.Second)
		test.EqOp(t, http.StatusBadRequest, h.redeem(reg, code).status)
	})

	T.Run("a zero refresh lifetime is an unset field, not an expired token", func(t *testing.T) {
		t.Parallel()

		h, clk := newTimedHarness(t, oauth2server.WithRefreshTokenTTL(0))

		reg := h.registerConfidential()
		tokens := h.exchange(reg)

		// A day in, which is nothing against the seven-day default and past any
		// lifetime a zero could have produced.
		clk.advance(24 * time.Hour)

		out := h.token(reg.ClientID, reg.ClientSecret, url.Values{
			"grant_type":    {oauth2server.GrantTypeRefreshToken},
			"refresh_token": {tokens.RefreshToken},
		})
		test.EqOp(t, http.StatusOK, out.status)
	})

	T.Run("an access token stops working on its own lifetime", func(t *testing.T) {
		t.Parallel()

		h, clk := newTimedHarness(t, oauth2server.WithAccessTokenTTL(2*time.Minute))

		reg := h.registerConfidential()
		tokens := h.exchange(reg)

		_, err := h.server.Authenticate(t.Context(), tokens.AccessToken)
		must.NoError(t, err)

		clk.advance(2*time.Minute + time.Second)

		_, err = h.server.Authenticate(t.Context(), tokens.AccessToken)
		test.ErrorIs(t, err, oauth2server.ErrExpired)
	})

	T.Run("a negative registration lifetime is the same as none", func(t *testing.T) {
		t.Parallel()

		h, clk := newTimedHarness(t, oauth2server.WithClientRegistrationTTL(-time.Hour))

		reg := h.registerConfidential()

		// A negative TTL that reached the record would have stamped an expiry
		// in the past, and every request this client makes would be answered as
		// an unknown client.
		clk.advance(365 * 24 * time.Hour)
		test.EqOp(t, http.StatusOK, h.exchange(reg).status)
	})
}

// A family that keeps rotating used to keep living, because every rotation
// minted a refresh token with a fresh lifetime ahead of it.
func TestServer_MaxSessionLifetime(T *testing.T) {
	T.Parallel()

	rotate := func(h *harness, reg *registration, refreshToken string) *tokenResponse {
		h.t.Helper()

		return h.token(reg.ClientID, reg.ClientSecret, url.Values{
			"grant_type":    {oauth2server.GrantTypeRefreshToken},
			"refresh_token": {refreshToken},
		})
	}

	T.Run("a rotation inside the bound succeeds and one past it is invalid_grant", func(t *testing.T) {
		t.Parallel()

		h, clk := newTimedHarness(t, oauth2server.WithMaxSessionLifetime(time.Hour))

		reg := h.registerConfidential()
		tokens := h.exchange(reg)

		// Rotated every ten minutes, which a refresh lifetime of seven days
		// would let go on for ever.
		current := tokens.RefreshToken
		for range 5 {
			clk.advance(10 * time.Minute)

			out := rotate(h, reg, current)
			must.EqOp(t, http.StatusOK, out.status)

			current = out.RefreshToken
		}

		// Fifty minutes in, still inside: one more rotation succeeds.
		clk.advance(9 * time.Minute)

		inside := rotate(h, reg, current)
		must.EqOp(t, http.StatusOK, inside.status)

		// And an hour from the redemption, however recently it rotated, the
		// family is over. The recovery is a fresh authorization.
		clk.advance(time.Minute)

		past := rotate(h, reg, inside.RefreshToken)
		test.EqOp(t, http.StatusBadRequest, past.status)
		test.EqOp(t, oauth2server.ErrorCodeInvalidGrant, past.Error)
	})

	T.Run("the tokens minted near the bound end with it", func(t *testing.T) {
		t.Parallel()

		h, clk := newTimedHarness(t, oauth2server.WithMaxSessionLifetime(time.Hour))

		reg := h.registerConfidential()
		tokens := h.exchange(reg)

		clk.advance(55 * time.Minute)

		out := rotate(h, reg, tokens.RefreshToken)
		must.EqOp(t, http.StatusOK, out.status)

		// Five minutes left of the session, so five minutes of access token —
		// not the fifteen the access lifetime would otherwise give it.
		test.EqOp(t, int64((5 * time.Minute).Seconds()), out.ExpiresIn)

		clk.advance(5 * time.Minute)

		_, err := h.server.Authenticate(t.Context(), out.AccessToken)
		test.ErrorIs(t, err, oauth2server.ErrExpired)
	})

	T.Run("a bound set after the family started still ends it, without spending the token", func(t *testing.T) {
		t.Parallel()

		// Minted by a server with no bound, so the refresh token's own expiry
		// is a week out and only the rotation's check can refuse it.
		unbounded, clk := newTimedHarness(t)

		reg := unbounded.registerConfidential()
		tokens := unbounded.exchange(reg)

		// The same store behind a server that has since been given a bound —
		// a deployment that turned the option on.
		bounded := newStoreHarness(t, unbounded.store,
			oauth2server.WithClock(clk.clk()), oauth2server.WithMaxSessionLifetime(time.Hour))

		clk.advance(2 * time.Hour)

		// Twice, and the second is the same refusal rather than a replay: the
		// token was not spent by being refused.
		for range 2 {
			out := rotate(bounded, reg, tokens.RefreshToken)
			test.EqOp(t, http.StatusBadRequest, out.status)
			test.EqOp(t, oauth2server.ErrorCodeInvalidGrant, out.Error)
		}

		// Nor was its family revoked: the server without the bound still
		// rotates it.
		test.EqOp(t, http.StatusOK, rotate(unbounded, reg, tokens.RefreshToken).status)
	})

	T.Run("no bound is the default", func(t *testing.T) {
		t.Parallel()

		h, clk := newTimedHarness(t)

		reg := h.registerConfidential()
		current := h.exchange(reg).RefreshToken

		// Thirty days, rotating every six: past any bound a default could
		// have meant, inside every refresh lifetime along the way.
		for range 5 {
			clk.advance(6 * 24 * time.Hour)

			out := rotate(h, reg, current)
			must.EqOp(t, http.StatusOK, out.status)

			current = out.RefreshToken
		}
	})

	T.Run("a negative bound is the same as none", func(t *testing.T) {
		t.Parallel()

		h, clk := newTimedHarness(t, oauth2server.WithMaxSessionLifetime(-time.Hour))

		reg := h.registerConfidential()
		tokens := h.exchange(reg)

		clk.advance(time.Hour)
		test.EqOp(t, http.StatusOK, rotate(h, reg, tokens.RefreshToken).status)
	})
}

func TestOptions_Metadata(T *testing.T) {
	T.Parallel()

	T.Run("the service documentation URL reaches the discovery document", func(t *testing.T) {
		t.Parallel()

		const docs = "https://docs.example/oauth"

		h := newHarness(t, oauth2server.WithServiceDocumentation(docs))
		test.EqOp(t, docs, h.server.Metadata().ServiceDocumentation)
	})

	T.Run("an unset one is omitted rather than empty", func(t *testing.T) {
		t.Parallel()

		h := newHarness(t)
		test.EqOp(t, "", h.server.Metadata().ServiceDocumentation)

		res := h.get(oauth2server.PathAuthorizationServerMetadata)
		test.StrNotContains(t, readBody(t, res), "service_documentation")
	})
}
