package oauth2server

import (
	"context"
	"time"

	"github.com/primandproper/primitives-go/v3/authentication/oauth2server/internal/lookup"
)

// Store is where an authorization server's five kinds of state live:
// registered clients, authorization codes, access tokens, refresh tokens, and
// the token families that have been revoked.
//
// It is one interface rather than five because the operations that matter
// span them. Redeeming a code consumes it and mints a token pair; rotating a
// refresh token consumes it and mints its successors; detecting a replay
// revokes a family that includes access tokens, and every create checks that
// revocation; ending a registration has to reach whatever it issued. Five
// interfaces would leave a caller holding five handles that have to be to the
// same database for any of that to be atomic, and nothing would say so.
//
// # Why the composites are shaped the way they are
//
// RedeemAuthorizationCode and RotateRefreshToken are not "consume, then
// create". That sequence, written as separate calls, has two failures, and both
// were this interface's before it had the composites.
//
// A replay racing a rotation leaves the new tokens alive. Request A consumes a
// refresh token; request B presents the same one, is told it was already
// redeemed, and revokes the family; then A writes its successors into the
// family B just revoked. Whoever sent A — which may be the thief — holds a live
// pair that reuse detection reported killing.
//
// A store blip signs the user out. If the create fails after the consume, the
// client is answered 500 and retries, as it should; the retry presents a token
// that is now redeemed, which is a replay, and the family goes.
//
// So the consume and both creates are one method, and an implementation owes
// its callers that they commit together or not at all — one transaction, one
// lock, whatever the backend makes available. The server's checks that need
// the consumed record (the client it was issued to, PKCE, scope narrowing) run
// inside that operation, in the issue function, before anything is written. An
// issue function that fails leaves the credential unredeemed, so a retry after
// a 5xx works; one that returns ErrCredentialForfeited has the credential spent
// and nothing else written, which is how a request that is not entitled to a
// credential still uses it up.
//
// The issue function runs inside the operation and must not call the Store: an
// implementation holding a lock or a transaction around it may deadlock. An
// implementation that retries its transaction on a serialization failure may
// call it more than once, and this package's issue functions are written to be
// called again.
//
// Expiry is inside the same operation for the same reason, and it is the case
// a map-backed store gets for free and a table does not. A store that checks
// `expires_at > now` in Go, between the read and the write, has a window in
// which a code expires and is redeemed anyway. The guard belongs in the
// predicate.
//
// # Revocation is a fact, not an event
//
// RevokeFamily records that the family is over, and every create — the two
// composites and CreateAuthorizationCode — refuses to write into a family so
// recorded, with ErrFamilyRevoked. The composites close the race above for a
// store that runs them serially; the fact closes it for one that does not, such
// as a database at READ COMMITTED, where the replay's revocation and the
// winner's insert can still interleave. The record has to outlive the longest
// token the family could hold, and RevokeFamily is told how long that is.
//
// # What is stored
//
// Digests, never credentials. Every method here takes and returns a hash — see
// Hash — and no implementation ever sees the value the client holds. That is
// invisible in a map that dies with the process and is the difference between
// a leaked database backup and a leaked database backup that authorizes people.
//
// # What is not here
//
// Every method below is one Server calls. The two things a deployment does to a
// store that the server does not are on interfaces of their own: removing dead
// records is Sweeper, and releasing what the store holds is io.Closer. The
// server never closes the store it was given; whatever built the store does.
//
// A store that wraps another by embedding a Store therefore offers neither,
// whatever it wraps: a type assertion to Sweeper or io.Closer fails, and nothing
// is swept or released. Such a wrapper forwards Sweep and Close itself.
//
// # Conformance
//
// authentication/oauth2server/oauth2servertest holds the behavior every
// implementation owes, written once. Run it against any Store, including one a
// consumer writes.
type Store interface {
	// CreateClient records a registration. An identifier already in use is
	// ErrClientExists rather than an overwrite: registrations are created by
	// anonymous callers, and a silent overwrite would let one of them take over
	// another's client by guessing an identifier.
	CreateClient(ctx context.Context, client *Client) error

	// GetClient reads a registration. A registration past its ExpiresAt is
	// ErrExpired, not a value the caller has to check.
	//
	// It runs on every Server.Authenticate as well as at the endpoints, and
	// is what stops a lapsed or withdrawn client's tokens there before a sweep
	// has reached them.
	GetClient(ctx context.Context, clientID string) (*Client, error)

	// DeleteClient removes a registration and revokes every token family it
	// was issued, in one operation. A registration that was already gone is
	// not an error — the caller wanted it gone.
	//
	// The revocation is not optional. Ending a registration has to reach what
	// it issued, or a deleted client's sessions keep working until their
	// tokens expire, held by a client nobody can authenticate as any more. Its
	// unredeemed authorization codes go the same way. Sweeper.Sweep owes the
	// same to a registration that lapsed.
	DeleteClient(ctx context.Context, clientID string) error

	// CreateAuthorizationCode records an issued code. A code naming a family
	// that has been revoked is ErrFamilyRevoked.
	CreateAuthorizationCode(ctx context.Context, code *AuthorizationCode) error

	// RedeemAuthorizationCode consumes the code and stores the pair issued for
	// it, in one atomic operation.
	//
	// issue is handed a copy of the code and returns the access and refresh
	// tokens to store; both are required. If it returns an error, nothing is
	// written and the code stays redeemable — unless the error wraps
	// ErrCredentialForfeited, in which case the code is consumed and nothing
	// else is written. Either way the error is returned as it was given. A
	// token issue returns whose hash is already in use is ErrRecordExists,
	// and one naming a revoked family is ErrFamilyRevoked; both leave the code
	// redeemable.
	//
	// A code that was already redeemed returns the record *and*
	// ErrAlreadyRedeemed, without calling issue. The record is not a courtesy:
	// RFC 6749 §4.1.2 says a replayed code should revoke what it previously
	// issued, and the caller cannot find those tokens without knowing which
	// family the code belongs to. AuthorizationCode.FamilyID is that field,
	// which is why it is on the code rather than only on the tokens — an
	// implementation that drops it leaves the replay detectable and
	// unanswerable.
	//
	// An absent code is ErrNotFound and an expired one ErrExpired, neither
	// calling issue nor marking anything. A code whose own family has been
	// revoked is ErrFamilyRevoked, likewise.
	RedeemAuthorizationCode(
		ctx context.Context,
		codeHash string,
		issue func(*AuthorizationCode) (*AccessToken, *RefreshToken, error),
	) (*AuthorizationCode, error)

	// GetAccessToken reads an access token. Expired, revoked, or in a revoked
	// family is ErrExpired — a resource server asking about a token it holds
	// wants a straight answer, and those are all the same answer to it.
	//
	// It takes an AccessTokenLookup, which only this package can fill in, so
	// that a request is authenticated by Server.Authenticate and never by this
	// read alone. A lookup whose Hash is empty is ErrEmptyIdentifier.
	//
	// It does not look at the registration the token was issued under.
	// Server.Authenticate does, through GetClient, so that a store wrapping
	// another to keep registrations somewhere else has one place to say so. An
	// implementation that checked its own clients here would refuse every token
	// such a wrapper issued.
	GetAccessToken(ctx context.Context, lookup AccessTokenLookup) (*AccessToken, error)

	// RevokeAccessToken marks one access token revoked. A token that is absent
	// or already revoked is not an error: RFC 7009 §2.2 requires the
	// revocation endpoint to answer 200 either way, and a store that
	// distinguished them would be inviting the endpoint to leak which tokens
	// exist.
	RevokeAccessToken(ctx context.Context, hash string) error

	// RotateRefreshToken consumes the refresh token and stores its successors,
	// in one atomic operation.
	//
	// issue is handed a copy of the token being rotated, and the contract is
	// RedeemAuthorizationCode's: an error leaves the token unredeemed, one
	// wrapping ErrCredentialForfeited consumes it and writes nothing else, and
	// a successor that collides or names a revoked family fails the whole
	// operation and writes nothing.
	//
	// A replay returns the record alongside ErrAlreadyRedeemed, without
	// calling issue, so that the family can be revoked. A revoked or expired
	// token is ErrExpired rather than a replay: it was never exchanged, so
	// revoking its family a second time would tell the caller a reuse happened
	// when what happened is that somebody signed out.
	RotateRefreshToken(
		ctx context.Context,
		tokenHash string,
		issue func(*RefreshToken) (*AccessToken, *RefreshToken, error),
	) (*RefreshToken, error)

	// GetRefreshToken reads a refresh token without consuming it.
	//
	// It exists for /revoke, which needs the record to learn whose token this
	// is and which family to end — and must not spend the token to find out.
	// An already-redeemed token is still returned: a sign-out arriving after a
	// rotation is the ordinary case, and the family it names is exactly what
	// needs revoking. Expired or revoked is ErrExpired.
	GetRefreshToken(ctx context.Context, hash string) (*RefreshToken, error)

	// RevokeFamily revokes every access and refresh token in a family, records
	// the family as revoked until the instant given, and reports how many
	// tokens it touched.
	//
	// until is the family's last possible token expiry, which the server
	// computes from its lifetimes: the family's start plus the maximum session
	// lifetime when one is set, otherwise the refresh token lifetime measured
	// from the revocation. Until then every create naming the family is
	// ErrFamilyRevoked; after it, a Sweeper may reclaim the record, because
	// nothing the family could still hold is live. Revoking a family already
	// recorded keeps the later of the two instants. A zero until is
	// ErrZeroDeadline.
	//
	// The count is for the caller's metric, not its control flow — a family
	// whose tokens have all expired legitimately revokes nothing.
	RevokeFamily(ctx context.Context, familyID string, until time.Time) (int64, error)
}

// AccessTokenLookup names the access token a Server is asking its Store about.
// Its Hash method returns the digest the token is stored under.
//
// Store.GetAccessToken answers for the token and not for the client it was
// issued to, so a caller treating it as authentication would accept a token
// whose client has been withdrawn. An implementation can name this type and read
// it, and a wrapper can pass it on, but only this package can build one that
// carries a hash. The zero value carries none, and every Store refuses it.
//
// A test of a Store gets one from oauth2servertest.AccessTokenLookup.
type AccessTokenLookup = lookup.AccessToken

// Sweeper is a store that can remove the records nothing will read again.
//
// It is separate from Store because the server never calls it: sweeping is the
// deployment's concern, run by a goroutine the implementation starts or by a
// scheduler outside it. A backend that expires records by itself has nothing to
// sweep and does not implement this.
//
// An implementation asserts it with `var _ oauth2server.Sweeper = (*T)(nil)`.
// The conformance suite finds a Sweeper by type assertion, so without that line
// a Sweep with the wrong signature is skipped rather than reported.
type Sweeper interface {
	// Sweep removes records whose deadlines have passed, reporting how many it
	// removed. A registration past its ExpiresAt is removed the way
	// Store.DeleteClient removes one, revoking what it issued.
	//
	// It is a garbage collector, not a security control: every Store read
	// already refuses an expired record, so a row this has not reached yet is
	// unusable. What it stops is the table growing with every code ever
	// issued, which under dynamic registration is a table an anonymous caller
	// can add to.
	//
	// The horizon is the implementation's own clock rather than the caller's
	// instant, because that is the clock every Store read refuses against. A
	// caller-supplied horizon would be a second opinion: an implementation
	// could be asked to reclaim a record it would still answer with, or to keep
	// one it would already refuse, and neither is a garbage collector's
	// decision to take. A test moves the horizon by moving the
	// implementation's clock.
	Sweep(ctx context.Context) (int64, error)
}

// SweepInterval bounds are shared by the store implementations that run their
// own sweep goroutine, so that "how often" means the same thing in both.
const (
	// DefaultSweepInterval is how often a store with a sweeper started removes
	// dead records when nothing says otherwise.
	//
	// Ten minutes, which is roughly two authorization-code lifetimes: often
	// enough that the code table stays near its steady-state size, rarely
	// enough that it is not a recurring full-table delete.
	DefaultSweepInterval = 10 * time.Minute
)
