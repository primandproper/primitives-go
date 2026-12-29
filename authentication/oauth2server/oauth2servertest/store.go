package oauth2servertest

import (
	stderrors "errors"
	"sync"
	"sync/atomic"
	"testing"
	"time"

	"github.com/primandproper/primitives-go/v3/authentication/oauth2server"
	"github.com/primandproper/primitives-go/v3/clock"
	platformerrors "github.com/primandproper/primitives-go/v3/errors"

	"github.com/shoenig/test"
	"github.com/shoenig/test/must"
)

const (
	// scopeRead and resourceAPI are the scope and audience the fixtures below
	// grant each other, named so a store that mixes two records up says which.
	scopeRead   = "read"
	resourceAPI = "https://api.example/"

	// past and future are how far from now the suite writes a deadline it
	// wants to be over or not over.
	//
	// A minute in each direction, which is absurd for an authorization code and
	// exactly the point: the database store evaluates these against its
	// server's clock rather than the test process's, and no skew worth having a
	// store at all lands inside a minute.
	past   = -time.Minute
	future = time.Minute

	// longPast is the deadline the sweep cases write, and sweepHorizon is how
	// far back the clock their store is stopped at reads — so a sweep reaches
	// only records this suite wrote for it and never the merely-expired ones
	// the cases above depend on.
	//
	// That separation is necessary rather than tidy. One database serves every
	// subtest at once, and Sweep has no scope: a store on the wall clock would
	// delete another parallel subtest's expired code out from under the
	// assertion that redeeming it reports ErrExpired, which would then report
	// ErrNotFound instead — a failure with nothing wrong behind it.
	longPast     = -2 * time.Hour
	sweepHorizon = -time.Hour

	// contenders is how many goroutines race to consume one credential in the
	// cases that prove exactly one of them wins.
	contenders = 8
)

// Factory builds one Store for one subtest, reading every deadline against c.
// It must hand back a usable instance and register whatever teardown that
// instance needs on tb — the suite never closes what a factory returns.
//
// The clock is a parameter rather than the implementation's default because
// Sweep has no horizon argument: it reclaims what its own clock says is dead,
// so the only way a test can say "sweep as of an hour ago" is to build a store
// that thinks it is an hour ago. Every case but the sweep ones is handed the
// wall clock and behaves as it always did.
//
// A backend whose state outlives the Store value needs no cleaning between
// subtests: every identifier the suite writes carries a unique suffix, so one
// database serves every subtest, every parallel run, and every rerun.
type Factory func(tb testing.TB, c clock.Clock) oauth2server.Store

// Option declares where an implementation stops honoring the full Store
// contract. Each one removes cases, so an implementation that declares nothing
// is held to all of it.
type Option func(*deviations)

type deviations struct {
	instanceLocalState bool
}

// WithInstanceLocalState declares that this Store keeps its records inside the
// Store value rather than somewhere a second instance could reach them.
//
// The memory store is this one, and it is not a testing detail: it is the
// reason a fleet running that store fails logins, because the authorization
// code is written by the replica that served /authorize and read by whichever
// replica serves /token. Declaring it here is the implementation saying out
// loud what its doc says in prose.
func WithInstanceLocalState() Option {
	return func(d *deviations) { d.instanceLocalState = true }
}

// Run asserts every behavior an oauth2server.Store owes its callers against
// the implementation build produces, as one parallel subtest per behavior. The
// oauth2server.Sweeper cases run when that implementation is one, and are
// skipped otherwise.
func Run(t *testing.T, build Factory, opts ...Option) {
	t.Helper()

	var d deviations
	for _, opt := range opts {
		if opt != nil {
			opt(&d)
		}
	}

	// Every case but the sweep ones wants the implementation's ordinary
	// behavior, so they are handed the wall clock and never see the seam.
	newStore := func(tb testing.TB) oauth2server.Store {
		tb.Helper()

		return build(tb, clock.NewClock())
	}

	runClientCases(t, newStore, d)
	runClientEndCases(t, newStore)
	runAuthorizationCodeCases(t, newStore)
	runRedemptionAtomicityCases(t, newStore)
	runAccessTokenCases(t, newStore)
	runRefreshTokenCases(t, newStore)
	runRotationAtomicityCases(t, newStore)
	runFamilyCases(t, newStore)
	runSweepCases(t, build)
}

// wallFactory is the shape the non-sweep groups take: a Factory with its clock
// already chosen.
type wallFactory func(tb testing.TB) oauth2server.Store

//nolint:gocognit // one subtest per behavior; splitting further would separate a case from its name.
func runClientCases(t *testing.T, newStore wallFactory, d deviations) {
	t.Helper()

	t.Run("a registered client round-trips every field", func(t *testing.T) {
		t.Parallel()

		ctx, store := t.Context(), newStore(t)
		client := newClient(future)

		must.NoError(t, store.CreateClient(ctx, client))

		got, err := store.GetClient(ctx, client.ID)
		must.NoError(t, err)
		must.NotNil(t, got)

		test.EqOp(t, client.ID, got.ID)
		test.EqOp(t, client.SecretHash, got.SecretHash)
		test.EqOp(t, client.Name, got.Name)
		test.EqOp(t, client.TokenEndpointAuthMethod, got.TokenEndpointAuthMethod)
		test.Eq(t, client.RedirectURIs, got.RedirectURIs)
		test.Eq(t, client.GrantTypes, got.GrantTypes)
		test.Eq(t, client.ResponseTypes, got.ResponseTypes)
		test.Eq(t, client.Scopes, got.Scopes)
		test.EqOp(t, client.DynamicallyRegistered, got.DynamicallyRegistered)
	})

	t.Run("a seeded client is not reported as dynamically registered", func(t *testing.T) {
		t.Parallel()

		// The round trip above holds the other value. A store that dropped the
		// field would hand every self-registered client a seeded one's trust, and
		// one that always set it would make users approve first-party clients.
		ctx, store := t.Context(), newStore(t)
		client := newClient(future)
		client.DynamicallyRegistered = false

		must.NoError(t, store.CreateClient(ctx, client))

		got, err := store.GetClient(ctx, client.ID)
		must.NoError(t, err)
		test.False(t, got.DynamicallyRegistered)
	})

	t.Run("a second registration under one identifier is refused", func(t *testing.T) {
		t.Parallel()

		ctx, store := t.Context(), newStore(t)
		client := newClient(future)

		must.NoError(t, store.CreateClient(ctx, client))

		// Not an overwrite. Registration is open to anonymous callers, so an
		// overwrite would let one of them take over another's client by
		// guessing an identifier.
		second := newClient(future)
		second.ID = client.ID
		second.Name = "impostor"

		test.ErrorIs(t, store.CreateClient(ctx, second), oauth2server.ErrClientExists)

		got, err := store.GetClient(ctx, client.ID)
		must.NoError(t, err)
		test.EqOp(t, client.Name, got.Name)
	})

	t.Run("an absent client is ErrNotFound", func(t *testing.T) {
		t.Parallel()

		got, err := newStore(t).GetClient(t.Context(), unique("nobody"))
		test.ErrorIs(t, err, oauth2server.ErrNotFound)
		test.Nil(t, got)
	})

	t.Run("a lapsed registration is ErrExpired", func(t *testing.T) {
		t.Parallel()

		ctx, store := t.Context(), newStore(t)
		client := newClient(past)

		must.NoError(t, store.CreateClient(ctx, client))

		got, err := store.GetClient(ctx, client.ID)
		test.ErrorIs(t, err, oauth2server.ErrExpired)
		test.ErrorIs(t, err, oauth2server.ErrNotFound)
		test.Nil(t, got)
	})

	t.Run("a registration with no expiry does not lapse", func(t *testing.T) {
		t.Parallel()

		ctx, store := t.Context(), newStore(t)
		client := newClient(future)
		// The zero time is "never", not "lapsed in year one" — the distinction
		// a naive `now.After(expiresAt)` gets backwards.
		client.ExpiresAt = time.Time{}

		must.NoError(t, store.CreateClient(ctx, client))

		got, err := store.GetClient(ctx, client.ID)
		must.NoError(t, err)
		must.NotNil(t, got)
		test.True(t, got.ExpiresAt.IsZero())
	})

	t.Run("deleting a client removes it, and deleting an absent one is not an error", func(t *testing.T) {
		t.Parallel()

		ctx, store := t.Context(), newStore(t)
		client := newClient(future)

		must.NoError(t, store.CreateClient(ctx, client))
		must.NoError(t, store.DeleteClient(ctx, client.ID))

		_, err := store.GetClient(ctx, client.ID)
		test.ErrorIs(t, err, oauth2server.ErrNotFound)

		// The caller wanted it gone and it is gone.
		test.NoError(t, store.DeleteClient(ctx, client.ID))
		test.NoError(t, store.DeleteClient(ctx, unique("never_existed")))
	})

	t.Run("what a read hands back cannot be written back through", func(t *testing.T) {
		t.Parallel()

		ctx, store := t.Context(), newStore(t)
		client := newClient(future)

		must.NoError(t, store.CreateClient(ctx, client))

		got, err := store.GetClient(ctx, client.ID)
		must.NoError(t, err)

		// A map-backed store that hands out its own pointer lets a caller add
		// a redirect URI to a registration by editing the value it read.
		got.RedirectURIs = append(got.RedirectURIs, "https://attacker.example/cb")
		got.SecretHash = ""

		reread, err := store.GetClient(ctx, client.ID)
		must.NoError(t, err)
		test.Eq(t, client.RedirectURIs, reread.RedirectURIs)
		test.EqOp(t, client.SecretHash, reread.SecretHash)
	})

	t.Run("a registration is visible to a second handle on the same store", func(t *testing.T) {
		t.Parallel()

		if d.instanceLocalState {
			t.Skip("declared WithInstanceLocalState: records do not outlive the Store value")
		}

		ctx := t.Context()
		writer, reader := newStore(t), newStore(t)
		client := newClient(future)

		must.NoError(t, writer.CreateClient(ctx, client))

		// This is the property the whole package exists for. A registration
		// written by the replica serving /register has to be readable by the
		// replica serving /token, or dynamic registration works only when the
		// load balancer happens not to spread the flow.
		got, err := reader.GetClient(ctx, client.ID)
		must.NoError(t, err)
		must.NotNil(t, got)
		test.EqOp(t, client.ID, got.ID)
	})

	t.Run("an empty identifier is refused rather than matching a row", func(t *testing.T) {
		t.Parallel()

		ctx, store := t.Context(), newStore(t)

		_, err := store.GetClient(ctx, "")
		test.ErrorIs(t, err, oauth2server.ErrEmptyIdentifier)

		test.ErrorIs(t, store.DeleteClient(ctx, ""), oauth2server.ErrEmptyIdentifier)
		test.ErrorIs(t, store.CreateClient(ctx, nil), oauth2server.ErrNilRecord)

		empty := newClient(future)
		empty.ID = ""
		test.ErrorIs(t, store.CreateClient(ctx, empty), oauth2server.ErrEmptyIdentifier)
	})
}

// Ending a registration has to reach whatever it issued.
func runClientEndCases(t *testing.T, newStore wallFactory) {
	t.Helper()

	t.Run("deleting a client makes everything it was issued unusable", func(t *testing.T) {
		t.Parallel()

		ctx, store := t.Context(), newStore(t)
		issued := issueSession(t, store, future, future)

		// And a code it has not redeemed yet, which would otherwise mint a
		// fresh pair for a client that no longer exists.
		pending := newCode(future, issued.client.ID)
		must.NoError(t, store.CreateAuthorizationCode(ctx, pending))

		must.NoError(t, store.DeleteClient(ctx, issued.client.ID))

		_, err := store.GetAccessToken(ctx, AccessTokenLookup(issued.access.Hash))
		test.ErrorIs(t, err, oauth2server.ErrNotFound)

		// Refused, and not as a replay: the session ended, nobody reused it.
		rotate := issuing(issued.successors())
		_, err = store.RotateRefreshToken(ctx, issued.refresh.Hash, rotate.forRefresh)
		test.ErrorIs(t, err, oauth2server.ErrNotFound)
		test.False(t, isReplay(err))
		test.EqOp(t, int64(0), rotate.calls.Load())

		redeem := issuing(newAccessToken(future, issued.client.ID, pending.FamilyID),
			newRefreshToken(future, issued.client.ID, pending.FamilyID))
		_, err = store.RedeemAuthorizationCode(ctx, pending.Hash, redeem.forCode)
		test.ErrorIs(t, err, oauth2server.ErrNotFound)
		test.False(t, isReplay(err))
		test.EqOp(t, int64(0), redeem.calls.Load())
	})

	t.Run("deleting one client leaves another's sessions alone", func(t *testing.T) {
		t.Parallel()

		ctx, store := t.Context(), newStore(t)
		doomed, spared := issueSession(t, store, future, future), issueSession(t, store, future, future)

		must.NoError(t, store.DeleteClient(ctx, doomed.client.ID))

		got, err := store.GetAccessToken(ctx, AccessTokenLookup(spared.access.Hash))
		must.NoError(t, err)
		test.EqOp(t, spared.client.ID, got.ClientID)

		_, err = store.RotateRefreshToken(ctx, spared.refresh.Hash, issuing(spared.successors()).forRefresh)
		test.NoError(t, err)
	})

	// The server asks GetClient about the registration. A store that also asked
	// its own table here would break any wrapper that keeps registrations
	// elsewhere, on the first authenticated request rather than at issuance.
	t.Run("a token is answered for when this store never held its client", func(t *testing.T) {
		t.Parallel()

		ctx, store := t.Context(), newStore(t)

		code := newCode(future, unique("elsewhere"))
		must.NoError(t, store.CreateAuthorizationCode(ctx, code))

		access := newAccessToken(future, code.ClientID, code.FamilyID)
		_, err := store.RedeemAuthorizationCode(ctx, code.Hash,
			issuing(access, newRefreshToken(future, code.ClientID, code.FamilyID)).forCode)
		must.NoError(t, err)

		got, err := store.GetAccessToken(ctx, AccessTokenLookup(access.Hash))
		must.NoError(t, err)
		test.EqOp(t, code.ClientID, got.ClientID)
	})
}

//nolint:gocognit // one subtest per behavior; splitting further would separate a case from its name.
func runAuthorizationCodeCases(t *testing.T, newStore wallFactory) {
	t.Helper()

	t.Run("an issued code round-trips through a redemption, and the pair is stored", func(t *testing.T) {
		t.Parallel()

		ctx, store := t.Context(), newStore(t)
		client := newClient(future)
		must.NoError(t, store.CreateClient(ctx, client))

		code := newCode(future, client.ID)
		must.NoError(t, store.CreateAuthorizationCode(ctx, code))

		access := newAccessToken(future, client.ID, code.FamilyID)
		refresh := newRefreshToken(future, client.ID, code.FamilyID)

		var seen *oauth2server.AuthorizationCode

		got, err := store.RedeemAuthorizationCode(ctx, code.Hash,
			func(c *oauth2server.AuthorizationCode) (*oauth2server.AccessToken, *oauth2server.RefreshToken, error) {
				seen = c
				return access, refresh, nil
			})
		must.NoError(t, err)
		must.NotNil(t, got)

		// What the issue function is handed is the whole record: the server's
		// checks run against it, so a field missing here is a check that
		// passes against an empty string.
		for _, redeemed := range []*oauth2server.AuthorizationCode{seen, got} {
			must.NotNil(t, redeemed)
			test.EqOp(t, code.ClientID, redeemed.ClientID)
			test.EqOp(t, code.FamilyID, redeemed.FamilyID)
			test.EqOp(t, code.RedirectURI, redeemed.RedirectURI)
			test.EqOp(t, code.CodeChallenge, redeemed.CodeChallenge)
			test.EqOp(t, code.Subject.ID, redeemed.Subject.ID)
			test.Eq(t, code.Subject.Claims, redeemed.Subject.Claims)
			test.Eq(t, code.Scopes, redeemed.Scopes)
			test.Eq(t, code.Resources, redeemed.Resources)
		}

		storedAccess, err := store.GetAccessToken(ctx, AccessTokenLookup(access.Hash))
		must.NoError(t, err)
		test.EqOp(t, code.FamilyID, storedAccess.FamilyID)

		storedRefresh, err := store.GetRefreshToken(ctx, refresh.Hash)
		must.NoError(t, err)
		test.EqOp(t, code.FamilyID, storedRefresh.FamilyID)
	})

	t.Run("a second redemption is a replay, and says which code was replayed", func(t *testing.T) {
		t.Parallel()

		ctx, store := t.Context(), newStore(t)
		issued := issueSession(t, store, future, future)

		again := issuing(issued.successors())

		replayed, err := store.RedeemAuthorizationCode(ctx, issued.code.Hash, again.forCode)
		test.ErrorIs(t, err, oauth2server.ErrAlreadyRedeemed)

		// Nothing is minted for a replay.
		test.EqOp(t, int64(0), again.calls.Load())

		// The record comes back with the error. Without it the caller cannot
		// find what this code issued, and revoking that is the entire response
		// to a replay.
		must.NotNil(t, replayed)
		test.EqOp(t, issued.code.ClientID, replayed.ClientID)
		test.EqOp(t, issued.code.Subject.ID, replayed.Subject.ID)

		// And the family with it, which is the field the revocation is by. A
		// store that dropped it would satisfy every other case here and leave
		// the replay detectable and unanswerable.
		test.EqOp(t, issued.code.FamilyID, replayed.FamilyID)
	})

	t.Run("an absent code is ErrNotFound", func(t *testing.T) {
		t.Parallel()

		issue := issuing(nil, nil)

		got, err := newStore(t).RedeemAuthorizationCode(t.Context(), oauth2server.Hash(unique("nothing")), issue.forCode)
		test.ErrorIs(t, err, oauth2server.ErrNotFound)
		test.Nil(t, got)
		test.EqOp(t, int64(0), issue.calls.Load())
	})

	t.Run("an expired code is refused and is not thereby marked redeemed", func(t *testing.T) {
		t.Parallel()

		ctx, store := t.Context(), newStore(t)
		code := newCode(past, unique("client"))

		must.NoError(t, store.CreateAuthorizationCode(ctx, code))

		issue := issuing(nil, nil)

		got, err := store.RedeemAuthorizationCode(ctx, code.Hash, issue.forCode)
		test.ErrorIs(t, err, oauth2server.ErrExpired)
		test.Nil(t, got)

		// The second half is the one a guarded UPDATE gets right and a
		// read-check-write does not: a failed redemption must not have written
		// anything, or the next attempt reports a replay that never happened
		// and revokes a family over it.
		_, err = store.RedeemAuthorizationCode(ctx, code.Hash, issue.forCode)
		test.ErrorIs(t, err, oauth2server.ErrExpired)
		test.False(t, isReplay(err))
		test.EqOp(t, int64(0), issue.calls.Load())
	})

	t.Run("concurrent redemptions of one code produce exactly one success", func(t *testing.T) {
		t.Parallel()

		ctx, store := t.Context(), newStore(t)
		client := newClient(future)
		must.NoError(t, store.CreateClient(ctx, client))

		code := newCode(future, client.ID)
		must.NoError(t, store.CreateAuthorizationCode(ctx, code))

		var (
			wg        sync.WaitGroup
			succeeded atomic.Int64
			replayed  atomic.Int64
			start     = make(chan struct{})
		)

		errs := make([]error, contenders)

		for i := range contenders {
			wg.Go(func() {
				<-start

				issue := issuing(newAccessToken(future, client.ID, code.FamilyID),
					newRefreshToken(future, client.ID, code.FamilyID))

				redeemed, err := store.RedeemAuthorizationCode(ctx, code.Hash, issue.forCode)
				switch {
				case err == nil:
					succeeded.Add(1)

					if redeemed == nil {
						errs[i] = oauth2server.ErrNilRecord
					}
				case isReplay(err):
					replayed.Add(1)
				default:
					errs[i] = err
				}
			})
		}

		close(start)
		wg.Wait()

		for _, err := range errs {
			must.NoError(t, err)
		}

		// One token pair per code. A store that reads and then writes lets two
		// of these through, and the credential that was supposed to be
		// single-use was used twice.
		test.EqOp(t, int64(1), succeeded.Load())
		test.EqOp(t, int64(contenders-1), replayed.Load())
	})

	t.Run("a second code under one hash is refused", func(t *testing.T) {
		t.Parallel()

		ctx, store := t.Context(), newStore(t)
		client := newClient(future)
		must.NoError(t, store.CreateClient(ctx, client))

		code := newCode(future, client.ID)
		must.NoError(t, store.CreateAuthorizationCode(ctx, code))

		// Not an overwrite, and the difference is a redemption. A code arriving
		// at a hash that already holds one is either a collision in the
		// generator or a caller reusing a value; overwriting would reset
		// redeemed_at, which is the only record that the first one was spent.
		second := newCode(future, "impostor")
		second.Hash = code.Hash

		test.ErrorIs(t, store.CreateAuthorizationCode(ctx, second), oauth2server.ErrRecordExists)

		got, err := store.RedeemAuthorizationCode(ctx, code.Hash, issuing(
			newAccessToken(future, client.ID, code.FamilyID),
			newRefreshToken(future, client.ID, code.FamilyID),
		).forCode)
		must.NoError(t, err)
		must.NotNil(t, got)
		test.EqOp(t, code.ClientID, got.ClientID)
	})

	t.Run("a code cannot be issued into a revoked family", func(t *testing.T) {
		t.Parallel()

		ctx, store := t.Context(), newStore(t)
		code := newCode(future, unique("client"))

		_, err := store.RevokeFamily(ctx, code.FamilyID, revokeUntil())
		must.NoError(t, err)

		test.ErrorIs(t, store.CreateAuthorizationCode(ctx, code), oauth2server.ErrFamilyRevoked)
	})

	t.Run("an empty hash is refused rather than matching a row", func(t *testing.T) {
		t.Parallel()

		ctx, store := t.Context(), newStore(t)

		_, err := store.RedeemAuthorizationCode(ctx, "", issuing(nil, nil).forCode)
		test.ErrorIs(t, err, oauth2server.ErrEmptyIdentifier)

		test.ErrorIs(t, store.CreateAuthorizationCode(ctx, nil), oauth2server.ErrNilRecord)

		// A record whose hash is empty is refused on the way in as well.
		// Storing it would put a row under a key every empty-string lookup
		// matches, which is the one credential nobody has to steal.
		empty := newCode(future, unique("client"))
		empty.Hash = ""
		test.ErrorIs(t, store.CreateAuthorizationCode(ctx, empty), oauth2server.ErrEmptyIdentifier)
	})

	t.Run("a redemption with nothing to issue is refused", func(t *testing.T) {
		t.Parallel()

		ctx, store := t.Context(), newStore(t)
		code := newCode(future, unique("client"))
		must.NoError(t, store.CreateAuthorizationCode(ctx, code))

		_, err := store.RedeemAuthorizationCode(ctx, code.Hash, nil)
		test.ErrorIs(t, err, oauth2server.ErrNilIssueFunc)
	})
}

// The consume and both creates commit together or not at all.
//
//nolint:gocognit // one subtest per behavior; splitting further would separate a case from its name.
func runRedemptionAtomicityCases(t *testing.T, newStore wallFactory) {
	t.Helper()

	// pending registers a client and issues it a code nobody has redeemed.
	pending := func(t *testing.T, store oauth2server.Store) (*oauth2server.Client, *oauth2server.AuthorizationCode) {
		t.Helper()

		client := newClient(future)
		must.NoError(t, store.CreateClient(t.Context(), client))

		code := newCode(future, client.ID)
		must.NoError(t, store.CreateAuthorizationCode(t.Context(), code))

		return client, code
	}

	t.Run("an issue function that fails leaves the code redeemable", func(t *testing.T) {
		t.Parallel()

		ctx, store := t.Context(), newStore(t)
		client, code := pending(t, store)

		// The error comes back as it was given, so the caller can tell its own
		// refusal from the store's.
		_, err := store.RedeemAuthorizationCode(ctx, code.Hash, failing(errIssueFailed).forCode)
		test.ErrorIs(t, err, errIssueFailed)

		// A 500 the client retries, and the retry works. Spending the code on
		// the way to failing would make that retry a replay.
		got, err := store.RedeemAuthorizationCode(ctx, code.Hash, issuing(
			newAccessToken(future, client.ID, code.FamilyID),
			newRefreshToken(future, client.ID, code.FamilyID),
		).forCode)
		must.NoError(t, err)
		must.NotNil(t, got)
	})

	t.Run("a pair that cannot be stored leaves the code redeemable and nothing written", func(t *testing.T) {
		t.Parallel()

		ctx, store := t.Context(), newStore(t)
		client, code := pending(t, store)
		existing := issueSession(t, store, future, future)

		// The access token collides with one already stored, so the write that
		// follows the consume fails — the store blip, made deterministic.
		collides := newAccessToken(future, client.ID, code.FamilyID)
		collides.Hash = existing.access.Hash
		orphan := newRefreshToken(future, client.ID, code.FamilyID)

		_, err := store.RedeemAuthorizationCode(ctx, code.Hash, issuing(collides, orphan).forCode)
		test.ErrorIs(t, err, oauth2server.ErrRecordExists)

		// Not half a pair: the refresh token that would have been written
		// beside the failed access token is not there either.
		_, err = store.GetRefreshToken(ctx, orphan.Hash)
		test.ErrorIs(t, err, oauth2server.ErrNotFound)

		got, err := store.RedeemAuthorizationCode(ctx, code.Hash, issuing(
			newAccessToken(future, client.ID, code.FamilyID),
			newRefreshToken(future, client.ID, code.FamilyID),
		).forCode)
		must.NoError(t, err)
		must.NotNil(t, got)
	})

	t.Run("a nil token from the issue function is refused and the code left redeemable", func(t *testing.T) {
		t.Parallel()

		ctx, store := t.Context(), newStore(t)
		client, code := pending(t, store)

		_, err := store.RedeemAuthorizationCode(ctx, code.Hash,
			issuing(newAccessToken(future, client.ID, code.FamilyID), nil).forCode)
		test.ErrorIs(t, err, oauth2server.ErrNilRecord)

		_, err = store.RedeemAuthorizationCode(ctx, code.Hash, issuing(
			newAccessToken(future, client.ID, code.FamilyID),
			newRefreshToken(future, client.ID, code.FamilyID),
		).forCode)
		test.NoError(t, err)
	})

	t.Run("a forfeited code is spent and nothing else is written", func(t *testing.T) {
		t.Parallel()

		ctx, store := t.Context(), newStore(t)
		_, code := pending(t, store)

		forfeit := platformerrors.Wrap(oauth2server.ErrCredentialForfeited, "presented by the wrong client")

		_, err := store.RedeemAuthorizationCode(ctx, code.Hash, failing(forfeit).forCode)
		test.ErrorIs(t, err, oauth2server.ErrCredentialForfeited)

		// Spent: the request was not entitled to the code, and leaving it
		// redeemable would let whoever holds it try again with other
		// parameters.
		replayed, err := store.RedeemAuthorizationCode(ctx, code.Hash, issuing(nil, nil).forCode)
		test.ErrorIs(t, err, oauth2server.ErrAlreadyRedeemed)
		must.NotNil(t, replayed)
		test.EqOp(t, code.FamilyID, replayed.FamilyID)
	})

	t.Run("a code whose family was revoked is refused without being spent", func(t *testing.T) {
		t.Parallel()

		ctx, store := t.Context(), newStore(t)
		client, code := pending(t, store)

		_, err := store.RevokeFamily(ctx, code.FamilyID, revokeUntil())
		must.NoError(t, err)

		issue := issuing(newAccessToken(future, client.ID, code.FamilyID), newRefreshToken(future, client.ID, code.FamilyID))

		for range 2 {
			// The same answer both times, and not a replay: nothing was
			// redeemed, the family is simply over.
			_, err = store.RedeemAuthorizationCode(ctx, code.Hash, issue.forCode)
			test.ErrorIs(t, err, oauth2server.ErrFamilyRevoked)
			test.False(t, isReplay(err))
		}

		test.EqOp(t, int64(0), issue.calls.Load())
	})

	t.Run("a pair issued into a revoked family is refused and the code left redeemable", func(t *testing.T) {
		t.Parallel()

		ctx, store := t.Context(), newStore(t)
		client, code := pending(t, store)
		revoked := unique("revoked")

		_, err := store.RevokeFamily(ctx, revoked, revokeUntil())
		must.NoError(t, err)

		// The store checks what it is asked to write, not only what it is
		// asked to consume: a create into a revoked family is the write a
		// racing rotation would make after its replay had already revoked the
		// family, and refusing it is what keeps the revocation a fact.
		_, err = store.RedeemAuthorizationCode(ctx, code.Hash, issuing(
			newAccessToken(future, client.ID, revoked),
			newRefreshToken(future, client.ID, revoked),
		).forCode)
		test.ErrorIs(t, err, oauth2server.ErrFamilyRevoked)

		_, err = store.RedeemAuthorizationCode(ctx, code.Hash, issuing(
			newAccessToken(future, client.ID, code.FamilyID),
			newRefreshToken(future, client.ID, code.FamilyID),
		).forCode)
		test.NoError(t, err)
	})
}

func runAccessTokenCases(t *testing.T, newStore wallFactory) {
	t.Helper()

	t.Run("an issued access token round-trips", func(t *testing.T) {
		t.Parallel()

		ctx, store := t.Context(), newStore(t)
		issued := issueSession(t, store, future, future)
		token := issued.access

		got, err := store.GetAccessToken(ctx, AccessTokenLookup(token.Hash))
		must.NoError(t, err)
		must.NotNil(t, got)

		test.EqOp(t, token.ClientID, got.ClientID)
		test.EqOp(t, token.FamilyID, got.FamilyID)
		test.EqOp(t, token.Subject.ID, got.Subject.ID)
		test.Eq(t, token.Subject.Claims, got.Subject.Claims)
		test.Eq(t, token.Scopes, got.Scopes)

		// The audience is what stops a token minted for one resource server
		// being replayed at another, so it has to survive the round trip.
		test.Eq(t, token.Audience, got.Audience)
	})

	t.Run("an absent access token is ErrNotFound", func(t *testing.T) {
		t.Parallel()

		got, err := newStore(t).GetAccessToken(t.Context(), AccessTokenLookup(oauth2server.Hash(unique("nothing"))))
		test.ErrorIs(t, err, oauth2server.ErrNotFound)
		test.Nil(t, got)
	})

	t.Run("an expired access token is ErrExpired", func(t *testing.T) {
		t.Parallel()

		ctx, store := t.Context(), newStore(t)
		issued := issueSession(t, store, past, future)

		got, err := store.GetAccessToken(ctx, AccessTokenLookup(issued.access.Hash))
		test.ErrorIs(t, err, oauth2server.ErrExpired)
		test.Nil(t, got)
	})

	t.Run("a revoked access token stops reading as usable", func(t *testing.T) {
		t.Parallel()

		ctx, store := t.Context(), newStore(t)
		issued := issueSession(t, store, future, future)

		must.NoError(t, store.RevokeAccessToken(ctx, issued.access.Hash))

		got, err := store.GetAccessToken(ctx, AccessTokenLookup(issued.access.Hash))
		test.ErrorIs(t, err, oauth2server.ErrExpired)
		test.Nil(t, got)
	})

	t.Run("revoking is idempotent and never reports what does not exist", func(t *testing.T) {
		t.Parallel()

		ctx, store := t.Context(), newStore(t)
		issued := issueSession(t, store, future, future)

		// RFC 7009 §2.2 has /revoke answer 200 whatever it was given, so a
		// store that distinguished "revoked" from "never existed" would be
		// inviting that endpoint to leak which tokens exist.
		test.NoError(t, store.RevokeAccessToken(ctx, issued.access.Hash))
		test.NoError(t, store.RevokeAccessToken(ctx, issued.access.Hash))
		test.NoError(t, store.RevokeAccessToken(ctx, oauth2server.Hash(unique("nothing"))))
	})

	t.Run("an empty hash is refused rather than matching a row", func(t *testing.T) {
		t.Parallel()

		ctx, store := t.Context(), newStore(t)

		_, err := store.GetAccessToken(ctx, oauth2server.AccessTokenLookup{})
		test.ErrorIs(t, err, oauth2server.ErrEmptyIdentifier)
		test.ErrorIs(t, store.RevokeAccessToken(ctx, ""), oauth2server.ErrEmptyIdentifier)
	})
}

//nolint:gocognit // one subtest per behavior; splitting further would separate a case from its name.
func runRefreshTokenCases(t *testing.T, newStore wallFactory) {
	t.Helper()

	t.Run("an issued refresh token round-trips through a rotation, and its successors are stored", func(t *testing.T) {
		t.Parallel()

		ctx, store := t.Context(), newStore(t)
		issued := issueSession(t, store, future, future)
		token := issued.refresh
		access, refresh := issued.successors()

		var seen *oauth2server.RefreshToken

		got, err := store.RotateRefreshToken(ctx, token.Hash,
			func(r *oauth2server.RefreshToken) (*oauth2server.AccessToken, *oauth2server.RefreshToken, error) {
				seen = r
				return access, refresh, nil
			})
		must.NoError(t, err)

		for _, rotated := range []*oauth2server.RefreshToken{seen, got} {
			must.NotNil(t, rotated)
			test.EqOp(t, token.ClientID, rotated.ClientID)
			test.EqOp(t, token.FamilyID, rotated.FamilyID)
			test.EqOp(t, token.Subject.ID, rotated.Subject.ID)
			test.Eq(t, token.Scopes, rotated.Scopes)
			test.Eq(t, token.Audience, rotated.Audience)
			test.Eq(t, token.Resources, rotated.Resources)

			// The family's start is what bounds a session however often it
			// rotates, so a store that dropped it would reset the bound with
			// every refresh.
			test.True(t, token.FamilyIssuedAt.Equal(rotated.FamilyIssuedAt))
		}

		_, err = store.GetAccessToken(ctx, AccessTokenLookup(access.Hash))
		test.NoError(t, err)

		stored, err := store.GetRefreshToken(ctx, refresh.Hash)
		must.NoError(t, err)
		test.True(t, refresh.FamilyIssuedAt.Equal(stored.FamilyIssuedAt))
	})

	t.Run("a replayed refresh token names its family", func(t *testing.T) {
		t.Parallel()

		ctx, store := t.Context(), newStore(t)
		issued := issueSession(t, store, future, future)

		_, err := store.RotateRefreshToken(ctx, issued.refresh.Hash, issuing(issued.successors()).forRefresh)
		must.NoError(t, err)

		again := issuing(issued.successors())

		replayed, err := store.RotateRefreshToken(ctx, issued.refresh.Hash, again.forRefresh)
		test.ErrorIs(t, err, oauth2server.ErrAlreadyRedeemed)
		test.EqOp(t, int64(0), again.calls.Load())

		// Rotation without this detects nothing: the replay is refused, the
		// copy the attacker is actually using keeps working, and nobody finds
		// out. The family identifier is what turns the refusal into a
		// revocation.
		must.NotNil(t, replayed)
		test.EqOp(t, issued.code.FamilyID, replayed.FamilyID)
	})

	t.Run("a revoked refresh token is expired rather than replayed", func(t *testing.T) {
		t.Parallel()

		ctx, store := t.Context(), newStore(t)
		issued := issueSession(t, store, future, future)

		_, err := store.RevokeFamily(ctx, issued.code.FamilyID, revokeUntil())
		must.NoError(t, err)

		got, err := store.RotateRefreshToken(ctx, issued.refresh.Hash, issuing(issued.successors()).forRefresh)

		// It was never exchanged, so calling it a replay would report a reuse
		// attack every time somebody signs out and their client retries.
		test.ErrorIs(t, err, oauth2server.ErrExpired)
		test.False(t, isReplay(err))
		test.Nil(t, got)
	})

	t.Run("an expired refresh token is refused and is not thereby marked redeemed", func(t *testing.T) {
		t.Parallel()

		ctx, store := t.Context(), newStore(t)
		issued := issueSession(t, store, future, past)

		_, err := store.RotateRefreshToken(ctx, issued.refresh.Hash, issuing(issued.successors()).forRefresh)
		test.ErrorIs(t, err, oauth2server.ErrExpired)

		_, err = store.RotateRefreshToken(ctx, issued.refresh.Hash, issuing(issued.successors()).forRefresh)
		test.ErrorIs(t, err, oauth2server.ErrExpired)
		test.False(t, isReplay(err))
	})

	t.Run("concurrent rotations of one refresh token produce exactly one success", func(t *testing.T) {
		t.Parallel()

		ctx, store := t.Context(), newStore(t)
		issued := issueSession(t, store, future, future)

		var (
			wg        sync.WaitGroup
			succeeded atomic.Int64
			replayed  atomic.Int64
			start     = make(chan struct{})
		)

		errs := make([]error, contenders)

		for i := range contenders {
			wg.Go(func() {
				<-start

				_, err := store.RotateRefreshToken(ctx, issued.refresh.Hash, issuing(issued.successors()).forRefresh)
				switch {
				case err == nil:
					succeeded.Add(1)
				case isReplay(err):
					replayed.Add(1)
				default:
					errs[i] = err
				}
			})
		}

		close(start)
		wg.Wait()

		for _, err := range errs {
			must.NoError(t, err)
		}

		// Two winners would mean two live refresh tokens in one family, which
		// is indistinguishable from the reuse this rotation exists to detect —
		// so the next honest refresh would revoke the user's own session.
		test.EqOp(t, int64(1), succeeded.Load())
		test.EqOp(t, int64(contenders-1), replayed.Load())
	})

	t.Run("reading a refresh token does not spend it", func(t *testing.T) {
		t.Parallel()

		ctx, store := t.Context(), newStore(t)
		issued := issueSession(t, store, future, future)

		got, err := store.GetRefreshToken(ctx, issued.refresh.Hash)
		must.NoError(t, err)
		must.NotNil(t, got)
		test.EqOp(t, issued.refresh.FamilyID, got.FamilyID)

		// /revoke reads a token to learn whose it is. If that read consumed it,
		// an honest rotation racing the sign-out would look like a replay, and
		// the endpoint that ends a session would be manufacturing evidence of
		// an attack.
		rotated, err := store.RotateRefreshToken(ctx, issued.refresh.Hash, issuing(issued.successors()).forRefresh)
		must.NoError(t, err)
		must.NotNil(t, rotated)
	})

	t.Run("a redeemed refresh token is still readable, and a revoked one is not", func(t *testing.T) {
		t.Parallel()

		ctx, store := t.Context(), newStore(t)
		redeemed, revoked := issueSession(t, store, future, future), issueSession(t, store, future, future)

		_, err := store.RotateRefreshToken(ctx, redeemed.refresh.Hash, issuing(redeemed.successors()).forRefresh)
		must.NoError(t, err)

		// A sign-out arriving after a rotation is the ordinary case, and the
		// family the spent token names is exactly what has to be revoked.
		got, err := store.GetRefreshToken(ctx, redeemed.refresh.Hash)
		must.NoError(t, err)
		must.NotNil(t, got)
		test.EqOp(t, redeemed.refresh.FamilyID, got.FamilyID)

		_, err = store.RevokeFamily(ctx, revoked.code.FamilyID, revokeUntil())
		must.NoError(t, err)

		_, err = store.GetRefreshToken(ctx, revoked.refresh.Hash)
		test.ErrorIs(t, err, oauth2server.ErrExpired)
	})

	t.Run("an absent refresh token is ErrNotFound", func(t *testing.T) {
		t.Parallel()

		ctx, store := t.Context(), newStore(t)

		// Distinct from the expired and revoked cases above, and the
		// distinction reaches /revoke: a token nobody issued is answered the
		// same way as one that was, and a store reporting a fault for it would
		// turn that endpoint into a 500.
		got, err := store.GetRefreshToken(ctx, oauth2server.Hash(unique("nothing")))
		test.ErrorIs(t, err, oauth2server.ErrNotFound)
		test.Nil(t, got)

		// And rotating one, which is the path /token takes. A rotation of a
		// token that does not exist is a refusal, not a replay — calling it
		// reuse would revoke a family over a credential this server never
		// issued.
		rotated, err := store.RotateRefreshToken(ctx, oauth2server.Hash(unique("nothing")), issuing(nil, nil).forRefresh)
		test.ErrorIs(t, err, oauth2server.ErrNotFound)
		test.False(t, isReplay(err))
		test.Nil(t, rotated)
	})

	t.Run("an empty hash is refused rather than matching a row", func(t *testing.T) {
		t.Parallel()

		ctx, store := t.Context(), newStore(t)

		_, err := store.RotateRefreshToken(ctx, "", issuing(nil, nil).forRefresh)
		test.ErrorIs(t, err, oauth2server.ErrEmptyIdentifier)

		_, err = store.GetRefreshToken(ctx, "")
		test.ErrorIs(t, err, oauth2server.ErrEmptyIdentifier)

		issued := issueSession(t, store, future, future)

		_, err = store.RotateRefreshToken(ctx, issued.refresh.Hash, nil)
		test.ErrorIs(t, err, oauth2server.ErrNilIssueFunc)
	})
}

// The consume and both creates of a rotation commit together or not at all.
func runRotationAtomicityCases(t *testing.T, newStore wallFactory) {
	t.Helper()

	t.Run("an issue function that fails leaves the token rotatable", func(t *testing.T) {
		t.Parallel()

		ctx, store := t.Context(), newStore(t)
		issued := issueSession(t, store, future, future)

		_, err := store.RotateRefreshToken(ctx, issued.refresh.Hash, failing(errIssueFailed).forRefresh)
		test.ErrorIs(t, err, errIssueFailed)

		// The store blip that used to sign the user out: the client is told
		// 500, retries with the token it holds, and the retry is a rotation
		// rather than a replay that revokes the family.
		rotated, err := store.RotateRefreshToken(ctx, issued.refresh.Hash, issuing(issued.successors()).forRefresh)
		must.NoError(t, err)
		must.NotNil(t, rotated)
	})

	t.Run("successors that cannot be stored leave the token rotatable and nothing written", func(t *testing.T) {
		t.Parallel()

		ctx, store := t.Context(), newStore(t)
		issued, existing := issueSession(t, store, future, future), issueSession(t, store, future, future)

		access, collides := issued.successors()
		collides.Hash = existing.refresh.Hash

		_, err := store.RotateRefreshToken(ctx, issued.refresh.Hash, issuing(access, collides).forRefresh)
		test.ErrorIs(t, err, oauth2server.ErrRecordExists)

		// The access token written before the failed refresh token would be a
		// session nobody can extend; the composite writes neither.
		_, err = store.GetAccessToken(ctx, AccessTokenLookup(access.Hash))
		test.ErrorIs(t, err, oauth2server.ErrNotFound)

		_, err = store.RotateRefreshToken(ctx, issued.refresh.Hash, issuing(issued.successors()).forRefresh)
		test.NoError(t, err)
	})

	t.Run("a forfeited token is spent and nothing else is written", func(t *testing.T) {
		t.Parallel()

		ctx, store := t.Context(), newStore(t)
		issued := issueSession(t, store, future, future)

		forfeit := platformerrors.Wrap(oauth2server.ErrCredentialForfeited, "presented by the wrong client")

		_, err := store.RotateRefreshToken(ctx, issued.refresh.Hash, failing(forfeit).forRefresh)
		test.ErrorIs(t, err, oauth2server.ErrCredentialForfeited)

		_, err = store.RotateRefreshToken(ctx, issued.refresh.Hash, issuing(issued.successors()).forRefresh)
		test.ErrorIs(t, err, oauth2server.ErrAlreadyRedeemed)
	})

	t.Run("successors issued into a revoked family are refused and the token left rotatable", func(t *testing.T) {
		t.Parallel()

		ctx, store := t.Context(), newStore(t)
		issued := issueSession(t, store, future, future)
		revoked := unique("revoked")

		_, err := store.RevokeFamily(ctx, revoked, revokeUntil())
		must.NoError(t, err)

		_, err = store.RotateRefreshToken(ctx, issued.refresh.Hash, issuing(
			newAccessToken(future, issued.client.ID, revoked),
			newRefreshToken(future, issued.client.ID, revoked),
		).forRefresh)
		test.ErrorIs(t, err, oauth2server.ErrFamilyRevoked)

		_, err = store.RotateRefreshToken(ctx, issued.refresh.Hash, issuing(issued.successors()).forRefresh)
		test.NoError(t, err)
	})

	t.Run("after a racing replay revokes the family, nothing issued to the winner is usable", func(t *testing.T) {
		t.Parallel()

		ctx, store := t.Context(), newStore(t)
		issued := issueSession(t, store, future, future)

		var (
			wg     sync.WaitGroup
			start  = make(chan struct{})
			winner atomic.Pointer[oauth2server.RefreshToken]
			access atomic.Pointer[oauth2server.AccessToken]
		)

		errs := make([]error, contenders)

		for i := range contenders {
			wg.Go(func() {
				<-start

				nextAccess, nextRefresh := issued.successors()

				previous, err := store.RotateRefreshToken(ctx, issued.refresh.Hash, issuing(nextAccess, nextRefresh).forRefresh)
				switch {
				case err == nil:
					winner.Store(nextRefresh)
					access.Store(nextAccess)
				case isReplay(err):
					// What the server does with a replay, in the same
					// goroutine: the loser revokes the family it names. That
					// revocation has to reach whatever the winner wrote, which
					// it cannot if the winner's write can land after it.
					if _, err = store.RevokeFamily(ctx, previous.FamilyID, revokeUntil()); err != nil {
						errs[i] = err
					}
				default:
					errs[i] = err
				}
			})
		}

		close(start)
		wg.Wait()

		for _, err := range errs {
			must.NoError(t, err)
		}

		must.NotNil(t, winner.Load())

		_, err := store.GetAccessToken(ctx, AccessTokenLookup(access.Load().Hash))
		test.ErrorIs(t, err, oauth2server.ErrNotFound)

		rotated, err := store.RotateRefreshToken(ctx, winner.Load().Hash, issuing(issued.successors()).forRefresh)
		test.ErrorIs(t, err, oauth2server.ErrNotFound)
		test.Nil(t, rotated)
	})
}

func runFamilyCases(t *testing.T, newStore wallFactory) {
	t.Helper()

	t.Run("revoking a family reaches both kinds of token and stops at its edge", func(t *testing.T) {
		t.Parallel()

		ctx, store := t.Context(), newStore(t)
		doomed, spared := issueSession(t, store, future, future), issueSession(t, store, future, future)

		revoked, err := store.RevokeFamily(ctx, doomed.code.FamilyID, revokeUntil())
		must.NoError(t, err)
		test.EqOp(t, int64(2), revoked)

		_, err = store.GetAccessToken(ctx, AccessTokenLookup(doomed.access.Hash))
		test.ErrorIs(t, err, oauth2server.ErrExpired)

		_, err = store.RotateRefreshToken(ctx, doomed.refresh.Hash, issuing(doomed.successors()).forRefresh)
		test.ErrorIs(t, err, oauth2server.ErrExpired)

		// A reuse in one family is not evidence about another, and a store
		// that revoked by subject rather than by family would sign the user
		// out of every device over one stolen token.
		got, err := store.GetAccessToken(ctx, AccessTokenLookup(spared.access.Hash))
		must.NoError(t, err)
		must.NotNil(t, got)

		kept, err := store.RotateRefreshToken(ctx, spared.refresh.Hash, issuing(spared.successors()).forRefresh)
		must.NoError(t, err)
		must.NotNil(t, kept)
	})

	t.Run("revoking a family twice revokes nothing the second time", func(t *testing.T) {
		t.Parallel()

		ctx, store := t.Context(), newStore(t)
		issued := issueSession(t, store, future, future)

		first, err := store.RevokeFamily(ctx, issued.code.FamilyID, revokeUntil())
		must.NoError(t, err)
		test.EqOp(t, int64(2), first)

		// The count is for a metric, not for control flow, so it reports what
		// this call changed rather than what the family contains.
		second, err := store.RevokeFamily(ctx, issued.code.FamilyID, revokeUntil())
		must.NoError(t, err)
		test.EqOp(t, int64(0), second)
	})

	t.Run("revoking an unknown family is not an error, and it is still remembered", func(t *testing.T) {
		t.Parallel()

		ctx, store := t.Context(), newStore(t)
		family := unique("never_issued")

		revoked, err := store.RevokeFamily(ctx, family, revokeUntil())
		must.NoError(t, err)
		test.EqOp(t, int64(0), revoked)

		// Nothing was there to mark, and the family is over all the same: a
		// revocation that arrives before the write it is racing is the case
		// the record exists for.
		code := newCode(future, unique("client"))
		code.FamilyID = family
		test.ErrorIs(t, store.CreateAuthorizationCode(ctx, code), oauth2server.ErrFamilyRevoked)
	})

	t.Run("a revocation needs an identifier and a deadline", func(t *testing.T) {
		t.Parallel()

		ctx, store := t.Context(), newStore(t)

		_, err := store.RevokeFamily(ctx, "", revokeUntil())
		test.ErrorIs(t, err, oauth2server.ErrEmptyIdentifier)

		_, err = store.RevokeFamily(ctx, unique("family"), time.Time{})
		test.ErrorIs(t, err, oauth2server.ErrZeroDeadline)
	})
}

// sweepStore is what the sweep cases need: a Store to write records through and
// read them back from, and the Sweeper that removes them.
type sweepStore interface {
	oauth2server.Store
	oauth2server.Sweeper
}

// newSweepStore builds a store stopped at the given instant, skipping the case
// when the implementation has no Sweep.
func newSweepStore(t *testing.T, build Factory, at time.Time) sweepStore {
	t.Helper()

	store := build(t, stoppedAt(at))

	sweepable, ok := store.(sweepStore)
	if !ok {
		t.Skipf("%T does not implement oauth2server.Sweeper: nothing here proves it removes dead records", store)
	}

	return sweepable
}

// runSweepCases covers oauth2server.Sweeper, which a Store need not implement.
func runSweepCases(t *testing.T, build Factory) {
	t.Helper()

	t.Run("a sweep removes what is past its deadline and nothing else", func(t *testing.T) {
		t.Parallel()

		ctx, store := t.Context(), newSweepStore(t, build, sweepAt())

		deadCode, liveCode := newCode(longPast, unique("client")), newCode(future, unique("client"))
		deadClient, liveClient := newClient(longPast), newClient(future)

		must.NoError(t, store.CreateAuthorizationCode(ctx, deadCode))
		must.NoError(t, store.CreateAuthorizationCode(ctx, liveCode))
		must.NoError(t, store.CreateClient(ctx, deadClient))
		must.NoError(t, store.CreateClient(ctx, liveClient))

		dead := issueSession(t, store, longPast, longPast)
		live := issueSession(t, store, future, future)

		// The count is deliberately not asserted. A shared database serves every
		// subtest at once, so another one's dead rows land in this number — and
		// another subtest's sweep may already have taken these ones, which is
		// correct behavior and would make any bound wrong. What a sweep did is
		// asserted by what is left, which is the thing a caller can observe.
		// The exact count belongs in a per-implementation test with a database
		// to itself.
		_, err := store.Sweep(ctx)
		must.NoError(t, err)

		_, err = store.RedeemAuthorizationCode(ctx, deadCode.Hash, issuing(nil, nil).forCode)
		test.ErrorIs(t, err, oauth2server.ErrNotFound)
		test.False(t, stderrors.Is(err, oauth2server.ErrExpired))

		got, err := store.RedeemAuthorizationCode(ctx, liveCode.Hash, issuing(
			newAccessToken(future, liveCode.ClientID, liveCode.FamilyID),
			newRefreshToken(future, liveCode.ClientID, liveCode.FamilyID),
		).forCode)
		must.NoError(t, err)
		must.NotNil(t, got)

		_, err = store.GetAccessToken(ctx, AccessTokenLookup(dead.access.Hash))
		test.ErrorIs(t, err, oauth2server.ErrNotFound)
		test.False(t, stderrors.Is(err, oauth2server.ErrExpired))

		kept, err := store.GetAccessToken(ctx, AccessTokenLookup(live.access.Hash))
		must.NoError(t, err)
		must.NotNil(t, kept)

		_, err = store.GetClient(ctx, deadClient.ID)
		test.ErrorIs(t, err, oauth2server.ErrNotFound)
		test.False(t, stderrors.Is(err, oauth2server.ErrExpired))

		registered, err := store.GetClient(ctx, liveClient.ID)
		must.NoError(t, err)
		must.NotNil(t, registered)
	})

	t.Run("a sweep ends what a lapsed registration issued", func(t *testing.T) {
		t.Parallel()

		ctx, store := t.Context(), newSweepStore(t, build, sweepAt())

		// Lapsed by the sweep's clock, with a refresh token that has not
		// expired. Rotation does not read the registration — /token
		// authenticates the client before it gets here — so until the sweep
		// reaches it, the store would rotate it.
		//
		// The registration is written last. On a shared database another
		// case's sweep can take it the moment it exists, which revokes the
		// family: before the session was issued, that would fail issuing it,
		// and after, it is what this case asserts.
		lapsed := newClient(longPast)
		issued := issueUnregisteredSession(t, store, lapsed, future, future)
		must.NoError(t, store.CreateClient(ctx, lapsed))

		_, err := store.Sweep(ctx)
		must.NoError(t, err)

		// A lapse is not a quieter way out than a deletion: the families go
		// with the registration.
		_, err = store.RotateRefreshToken(ctx, issued.refresh.Hash, issuing(issued.successors()).forRefresh)
		test.ErrorIs(t, err, oauth2server.ErrNotFound)
		test.False(t, isReplay(err))
	})

	t.Run("a sweep keeps a revoked token that has not expired", func(t *testing.T) {
		t.Parallel()

		ctx, store := t.Context(), newSweepStore(t, build, sweepAt())
		issued := issueSession(t, store, future, future)

		must.NoError(t, store.RevokeAccessToken(ctx, issued.access.Hash))

		_, err := store.Sweep(ctx)
		must.NoError(t, err)

		// Deleting it would turn "you signed out" into "no such token", which
		// is the difference between a log line an operator can act on and one
		// that looks like a client bug.
		_, err = store.GetAccessToken(ctx, AccessTokenLookup(issued.access.Hash))
		test.ErrorIs(t, err, oauth2server.ErrExpired)
		test.ErrorIs(t, err, oauth2server.ErrNotFound)
	})

	t.Run("a sweep with nothing to remove is not an error", func(t *testing.T) {
		t.Parallel()

		// A store stopped in the far past, so nothing any subtest wrote is
		// inside the predicate and the count is this sweep's alone even on a
		// shared database.
		swept, err := newSweepStore(t, build, time.Unix(0, 0).UTC()).Sweep(t.Context())
		must.NoError(t, err)
		test.EqOp(t, int64(0), swept)
	})
}
