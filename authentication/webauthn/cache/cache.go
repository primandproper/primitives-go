/*
Package cache stores WebAuthn ceremony state in a cache.Cache.

It is the store for a deployment that has redis and no relational database.
Ceremony state is small, lives for about a minute, and is discarded on use,
which is the shape a cache is best at — and unlike the session table, nothing
here has to be swept, because the cache reclaims its own entries.

# It only names its own entries

The challenge a Finish looks up is whatever the client put in its response, and
this store may share a cache, and a redis database, with entries that are not
its own. Every key is therefore prefixed with "webauthn:ceremony:", whatever
namespace the cache has, so a caller cannot name another component's entry and
have Consume delete it.

For the same reason a challenge that this module could not have issued is
ErrSessionNotFound without a lookup. An issued one is 32 random bytes as
unpadded base64url, 43 characters. A Begin given an option that substitutes a
challenge of another length therefore begins a ceremony this store will not
finish.

# Where it stops

Consume is a read followed by a delete, not one operation, because the
cache.Cache seam has nothing that fetches and removes atomically. Two requests
answering the same challenge in the same instant can therefore both be handed
the ceremony, where platform-go's authentication/webauthnsessions hands it to exactly one.
The window is the microseconds between the two round trips, and what fits in it
is a replay of an assertion the legitimate user just made — so the practical
cost is that one authentication may be counted twice, not that a stale
assertion becomes usable later. A deployment that wants the stronger guarantee
uses the database store, and this package declares the deviation to the
conformance suite rather than quietly passing it.

# A memory cache is not a deployment

Backed by cache/memory this store is per-process, which is exactly the failure
the WebAuthn ceremony is prone to: the challenge is issued by one replica and
answered on another, and the login fails for no reason the user can act on. Use
redis, or use the database store. Memory is for tests and for a single-process
service.
*/
package cache

import (
	"context"
	"encoding/base64"
	stderrors "errors"
	"time"

	"github.com/primandproper/primitives-go/v3/authentication/webauthn"
	"github.com/primandproper/primitives-go/v3/cache"
	platformerrors "github.com/primandproper/primitives-go/v3/errors"
	"github.com/primandproper/primitives-go/v3/internal/teardown"
	"github.com/primandproper/primitives-go/v3/observability"

	"github.com/go-webauthn/webauthn/protocol"
)

// serviceName names the loggers and spans this store emits.
const serviceName = "webauthn_cache"

// challengeKey is the span and log key the ceremony's challenge is recorded
// under, matching the key the relying party records it under, so that a Begin
// and its Finish join on one field.
const challengeKey = "webauthn.challenge"

// keyPrefix begins every key this store reads, writes or deletes. The rest of
// the key comes from the client, so this is what keeps it from naming an entry
// that belongs to something else sharing the cache.
const keyPrefix = "webauthn:ceremony:"

// SessionStore keeps WebAuthn ceremony state in a cache.
//
// It is exported, and returned by NewSessionStore, so a caller who has chosen
// cache-backed ceremony state can depend on that choice rather than on the
// webauthn.SessionStore seam.
type SessionStore struct {
	cache     cache.Cache[webauthn.SessionData]
	o11y      observability.Observer
	closing   teardown.Once
	ownsCache bool
}

var _ webauthn.SessionStore = (*SessionStore)(nil)

// NewSessionStore builds a SessionStore over a cache.
//
// The cache is required and has no default, because which one it is decides
// whether the store works at all: see the package documentation on why a memory
// cache is not a deployment.
//
// The cache's own default expiry is never used — every write carries the
// ceremony's remaining time — so a cache built solely for this can be
// configured with any expiry at all.
func NewSessionStore(c cache.Cache[webauthn.SessionData], opts ...Option) (*SessionStore, error) {
	if c == nil {
		return nil, ErrNilCache
	}

	o := newOptions(opts)

	return &SessionStore{
		cache:     c,
		o11y:      observability.NewObserver(serviceName, o.logger, o.tracerProvider),
		ownsCache: o.ownsCache,
	}, nil
}

// Close closes the cache if the store owns it — see WithOwnedCache — and does
// nothing otherwise.
func (s *SessionStore) Close() error {
	if !s.ownsCache {
		return nil
	}

	return platformerrors.Wrap(s.cache.Close(), "closing webauthn ceremony session cache")
}

// Shutdown is Close under the name a do container calls, and it
// stops waiting when ctx is done.
func (s *SessionStore) Shutdown(ctx context.Context) error {
	return s.closing.Do(ctx, s.Close)
}

// cacheKey is the key a challenge's ceremony is stored under.
func cacheKey(challenge string) string {
	return keyPrefix + challenge
}

// isWellFormed reports whether challenge has the shape of one this module
// issues: protocol.ChallengeLength bytes as unpadded base64url.
//
// Both lengths are checked because the decoder skips newlines, so a string of
// the right length can decode to too few bytes.
func isWellFormed(challenge string) bool {
	if len(challenge) != base64.RawURLEncoding.EncodedLen(protocol.ChallengeLength) {
		return false
	}

	decoded, err := base64.RawURLEncoding.DecodeString(challenge)

	return err == nil && len(decoded) == protocol.ChallengeLength
}

// Save stores a ceremony's state under its own challenge for ttl.
func (s *SessionStore) Save(ctx context.Context, session *webauthn.SessionData, ttl time.Duration) error {
	ctx, op := s.o11y.Begin(ctx)
	defer op.End()

	if err := webauthn.ValidateSession(session, ttl); err != nil {
		return err
	}

	op.Set(challengeKey, session.Challenge)

	if err := s.cache.Set(ctx, cacheKey(session.Challenge), session, cache.WithExpiry(ttl)); err != nil {
		return op.Error(err, "storing webauthn ceremony session")
	}

	return nil
}

// Consume returns the state stored under challenge and removes it.
//
// A challenge this module could not have issued is ErrSessionNotFound without
// touching the cache, and an entry that is not the session for challenge is
// ErrSessionNotFound and left where it is.
//
// The delete is not conditional on the read having won a race, because the
// cache seam offers no way to make it so. It is, however, unconditional in the
// other direction: the entry is removed even though this caller may not be the
// only one holding it, so a replay arriving a moment later still finds nothing.
func (s *SessionStore) Consume(ctx context.Context, challenge string) (*webauthn.SessionData, error) {
	ctx, op := s.o11y.Begin(ctx)
	defer op.End()

	if challenge == "" {
		return nil, webauthn.ErrChallengeRequired
	}

	op.Set(challengeKey, challenge)

	if !isWellFormed(challenge) {
		return nil, webauthn.ErrSessionNotFound
	}

	key := cacheKey(challenge)

	session, err := s.cache.Get(ctx, key)
	if err != nil {
		if stderrors.Is(err, cache.ErrNotFound) {
			return nil, webauthn.ErrSessionNotFound
		}

		return nil, op.Error(err, "reading webauthn ceremony session")
	}

	// A provider that reports a miss as a nil value rather than as ErrNotFound
	// is answered the same way. Handing back a nil session with a nil error
	// would put the panic in the caller.
	if session == nil {
		return nil, webauthn.ErrSessionNotFound
	}

	// The default codec decodes any map-shaped value into a zero session without
	// an error, so a successful read is not evidence that the entry is a
	// ceremony. One that is not this challenge's is not this store's to delete.
	if session.Challenge != challenge {
		return nil, webauthn.ErrSessionNotFound
	}

	if err = s.cache.Delete(ctx, key); err != nil && !stderrors.Is(err, cache.ErrNotFound) {
		// Returned, not logged and shrugged off. A delete that failed is a
		// challenge that can be answered again until it expires, and this is
		// the one operation in this package that is supposed to prevent that;
		// refusing the ceremony costs the user a retry, which is the cheaper
		// half of the trade.
		return nil, op.Error(err, "removing webauthn ceremony session")
	}

	return session, nil
}
