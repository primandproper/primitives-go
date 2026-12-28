package oauth2servertest

import (
	"context"
	stderrors "errors"
	"sync/atomic"
	"testing"
	"time"

	"github.com/primandproper/primitives-go/v3/authentication/oauth2server"
	"github.com/primandproper/primitives-go/v3/authentication/oauth2server/internal/lookup"
	"github.com/primandproper/primitives-go/v3/clock"
	platformerrors "github.com/primandproper/primitives-go/v3/errors"
	"github.com/primandproper/primitives-go/v3/identifiers"

	"github.com/shoenig/test/must"
)

// errIssueFailed is what the cases below hand a composite from an issue
// function that fails. It is none of the package's sentinels, so a store that
// recognized it would be recognizing something it was never told about.
var errIssueFailed = platformerrors.New("the issue function could not mint a pair")

// isReplay reports whether err is the replay outcome specifically, rather than
// the ErrNotFound it wraps. The suite branches on it as well as asserting it:
// the concurrent cases have to count replays without failing on them.
func isReplay(err error) bool {
	return stderrors.Is(err, oauth2server.ErrAlreadyRedeemed)
}

// AccessTokenLookup names the access token stored under hash, for a test that
// reads one back out of a Store.
//
// It is here because nothing outside oauth2server can build one: outside a test,
// a token is read by Server.Authenticate, which also asks whether its client is
// still registered.
func AccessTokenLookup(hash string) oauth2server.AccessTokenLookup {
	return lookup.NewAccessToken(hash)
}

// sweepAt is the instant the sweep cases sweep at: far enough back to reach
// what they wrote and not what any other case did. See sweepHorizon.
//
// It is now the instant their store is stopped at rather than an argument to
// Sweep, which is the same separation reached through the one lever the method
// still has.
func sweepAt() time.Time {
	return time.Now().UTC().Add(sweepHorizon)
}

// revokeUntil is the deadline the suite revokes a family until: an hour ahead,
// which outlives every token the suite writes and every clock skew worth having
// a store at all.
func revokeUntil() time.Time {
	return time.Now().UTC().Add(time.Hour)
}

// stoppedAt is a Clock that always reads at, so a store built against it
// reclaims and refuses exactly what was dead then.
func stoppedAt(at time.Time) clock.Clock { return stoppedClock{at: at} }

// stoppedClock is the Clock stoppedAt hands out.
type stoppedClock struct {
	at time.Time
}

var _ clock.Clock = stoppedClock{}

func (c stoppedClock) Now() time.Time                                   { return c.at }
func (c stoppedClock) Since(t time.Time) time.Duration                  { return c.at.Sub(t) }
func (c stoppedClock) Sleep(ctx context.Context, _ time.Duration) error { return ctx.Err() }

// NewTicker hands back a ticker that never fires rather than panicking: a
// factory is free to start the implementation's own sweep goroutine, and on a
// stopped clock the honest answer is that its next tick never comes.
func (c stoppedClock) NewTicker(time.Duration) clock.Ticker { return stoppedTicker{} }

// stoppedTicker is the never-firing ticker stoppedClock hands out.
type stoppedTicker struct{}

var _ clock.Ticker = stoppedTicker{}

func (stoppedTicker) Chan() <-chan time.Time { return nil }
func (stoppedTicker) Stop()                  {}

// unique returns an identifier no other subtest, parallel run, or rerun will
// produce, so one shared database can serve all of them.
func unique(prefix string) string {
	return prefix + "_" + identifiers.New()
}

// stamp is the instant every fixture is written against, at the resolution
// every store stamps with.
func stamp() time.Time {
	return time.Now().UTC().Truncate(time.Microsecond)
}

// newClient builds a registration whose deadline is offset from now.
func newClient(offset time.Duration) *oauth2server.Client {
	now := stamp()

	return &oauth2server.Client{
		CreatedAt:               now,
		ExpiresAt:               now.Add(offset),
		ID:                      unique("client"),
		SecretHash:              oauth2server.Hash(unique("secret")),
		Name:                    "Conformance Client",
		RedirectURIs:            []string{"https://client.example/callback", "http://127.0.0.1:8080/cb"},
		GrantTypes:              []string{oauth2server.GrantTypeAuthorizationCode, oauth2server.GrantTypeRefreshToken},
		ResponseTypes:           []string{oauth2server.ResponseTypeCode},
		Scopes:                  []string{scopeRead, "write"},
		TokenEndpointAuthMethod: oauth2server.AuthMethodClientSecret,
		DynamicallyRegistered:   true,
	}
}

// newCode builds an authorization code for clientID whose deadline is offset
// from now.
func newCode(offset time.Duration, clientID string) *oauth2server.AuthorizationCode {
	now := stamp()

	return &oauth2server.AuthorizationCode{
		IssuedAt:      now,
		ExpiresAt:     now.Add(offset),
		Hash:          oauth2server.Hash(unique("code")),
		ClientID:      clientID,
		FamilyID:      unique("family"),
		RedirectURI:   "https://client.example/callback",
		CodeChallenge: oauth2server.S256Challenge(unique("verifier")),
		Subject:       testSubject(),
		Scopes:        []string{scopeRead},
		Resources:     []string{resourceAPI},
	}
}

// newAccessToken builds an access token for clientID in family whose deadline
// is offset from now.
func newAccessToken(offset time.Duration, clientID, family string) *oauth2server.AccessToken {
	now := stamp()

	return &oauth2server.AccessToken{
		IssuedAt:  now,
		ExpiresAt: now.Add(offset),
		Hash:      oauth2server.Hash(unique("access")),
		ClientID:  clientID,
		FamilyID:  family,
		Subject:   testSubject(),
		Scopes:    []string{scopeRead},
		Audience:  []string{resourceAPI},
	}
}

// newRefreshToken builds a refresh token for clientID in family whose deadline
// is offset from now.
//
// FamilyIssuedAt is a whole second because the suite compares it for equality,
// and a store that keeps times to the second honors the contract.
func newRefreshToken(offset time.Duration, clientID, family string) *oauth2server.RefreshToken {
	now := stamp()

	return &oauth2server.RefreshToken{
		IssuedAt:       now,
		ExpiresAt:      now.Add(offset),
		FamilyIssuedAt: now.Add(-time.Second).Truncate(time.Second),
		Hash:           oauth2server.Hash(unique("refresh")),
		ClientID:       clientID,
		FamilyID:       family,
		Subject:        testSubject(),
		Scopes:         []string{scopeRead},
		Audience:       []string{resourceAPI},
		Resources:      []string{resourceAPI},
	}
}

// testSubject is the identity every record in this suite carries, including the
// application-shaped claims a store must round-trip without interpreting.
func testSubject() oauth2server.Subject {
	return oauth2server.Subject{
		ID:     unique("user"),
		Claims: map[string]string{"account_id": unique("account"), "role": "member"},
	}
}

// issuer is an issue function that hands back a fixed pair and counts how often
// it was called, for the cases that assert a composite did not call it.
type issuer struct {
	access  *oauth2server.AccessToken
	refresh *oauth2server.RefreshToken
	err     error
	calls   atomic.Int64
}

// issuing builds an issuer handing back access and refresh.
func issuing(access *oauth2server.AccessToken, refresh *oauth2server.RefreshToken) *issuer {
	return &issuer{access: access, refresh: refresh}
}

// failing builds an issuer that fails with err.
func failing(err error) *issuer {
	return &issuer{err: err}
}

func (i *issuer) answer() (*oauth2server.AccessToken, *oauth2server.RefreshToken, error) {
	i.calls.Add(1)

	if i.err != nil {
		return nil, nil, i.err
	}

	return i.access, i.refresh, nil
}

// forCode is the issuer as RedeemAuthorizationCode takes it.
func (i *issuer) forCode(*oauth2server.AuthorizationCode) (*oauth2server.AccessToken, *oauth2server.RefreshToken, error) {
	return i.answer()
}

// forRefresh is the issuer as RotateRefreshToken takes it.
func (i *issuer) forRefresh(*oauth2server.RefreshToken) (*oauth2server.AccessToken, *oauth2server.RefreshToken, error) {
	return i.answer()
}

// session is one client's redeemed authorization: the registration, the code,
// and the pair the code minted.
type session struct {
	client  *oauth2server.Client
	code    *oauth2server.AuthorizationCode
	access  *oauth2server.AccessToken
	refresh *oauth2server.RefreshToken
}

// issueSession registers a client, issues it a code, and redeems the code for
// a pair whose deadlines are accessOffset and refreshOffset from now.
//
// It is the only way a token reaches a store, because the composites are the
// only creates the interface has — which is the point of them. A token
// fixture therefore costs a registration and a code.
func issueSession(tb testing.TB, store oauth2server.Store, accessOffset, refreshOffset time.Duration) *session {
	tb.Helper()

	return issueSessionFor(tb, store, newClient(future), accessOffset, refreshOffset)
}

// issueSessionFor is issueSession for a registration the caller built.
func issueSessionFor(
	tb testing.TB,
	store oauth2server.Store,
	client *oauth2server.Client,
	accessOffset, refreshOffset time.Duration,
) *session {
	tb.Helper()

	must.NoError(tb, store.CreateClient(tb.Context(), client))

	return issueUnregisteredSession(tb, store, client, accessOffset, refreshOffset)
}

// issueUnregisteredSession is issueSessionFor without creating the
// registration, for a case that has to write it later or not at all.
func issueUnregisteredSession(
	tb testing.TB,
	store oauth2server.Store,
	client *oauth2server.Client,
	accessOffset, refreshOffset time.Duration,
) *session {
	tb.Helper()

	ctx := tb.Context()

	code := newCode(future, client.ID)
	must.NoError(tb, store.CreateAuthorizationCode(ctx, code))

	s := &session{
		client:  client,
		code:    code,
		access:  newAccessToken(accessOffset, client.ID, code.FamilyID),
		refresh: newRefreshToken(refreshOffset, client.ID, code.FamilyID),
	}

	_, err := store.RedeemAuthorizationCode(ctx, code.Hash, issuing(s.access, s.refresh).forCode)
	must.NoError(tb, err)

	return s
}

// successors builds the pair a rotation of s's refresh token would mint, in
// s's family.
func (s *session) successors() (*oauth2server.AccessToken, *oauth2server.RefreshToken) {
	return newAccessToken(future, s.client.ID, s.code.FamilyID), newRefreshToken(future, s.client.ID, s.code.FamilyID)
}
