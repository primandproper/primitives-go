package memory

import (
	"context"
	stderrors "errors"
	"io"
	"maps"
	"sync"
	"time"

	"github.com/primandproper/primitives-go/v3/authentication/oauth2server"
	"github.com/primandproper/primitives-go/v3/clock"
	"github.com/primandproper/primitives-go/v3/observability"
)

// serviceName names the loggers and spans this store emits.
const serviceName = "oauth2server_memory"

var (
	_ oauth2server.Store   = (*Store)(nil)
	_ oauth2server.Sweeper = (*Store)(nil)
	_ io.Closer            = (*Store)(nil)
)

// Store keeps every authorization server record in maps behind one mutex.
//
// One mutex rather than one per map, because the operations that matter span
// maps: a redemption consumes a code and writes two tokens, revoking a family
// touches both token maps and the record of revoked families, and every one of
// those has to be atomic against everything else. Five locks would make that a
// lock-ordering problem in a type whose entire job is to be the simple one.
type Store struct {
	clock clock.Clock
	o11y  observability.Observer

	clients map[string]*oauth2server.Client
	codes   map[string]*oauth2server.AuthorizationCode
	access  map[string]*oauth2server.AccessToken
	refresh map[string]*oauth2server.RefreshToken

	// revoked records each revoked family against the instant the record may
	// be forgotten. It is what refuses a write into a family after the
	// revocation has already marked every token the family held.
	revoked map[string]time.Time

	mu sync.Mutex
}

// NewStore builds an in-memory Store.
//
// It is for tests, for single-process development, and for nothing else. Two
// replicas do not share it, which under this package's flow means the
// authorization code issued by one replica cannot be redeemed at the other —
// so a login fails whenever the load balancer does its job. A restart loses
// every registered client, which under dynamic registration is every client
// there is. Deployments want a SQL-backed store.
func NewStore(opts ...Option) *Store {
	o := newOptions(opts)

	s := &Store{
		clock:   o.clock,
		o11y:    observability.NewObserver(serviceName, o.logger, o.tracerProvider),
		clients: map[string]*oauth2server.Client{},
		codes:   map[string]*oauth2server.AuthorizationCode{},
		access:  map[string]*oauth2server.AccessToken{},
		refresh: map[string]*oauth2server.RefreshToken{},
		revoked: map[string]time.Time{},
	}

	if o.sweepCtx != nil {
		go s.sweepEvery(o.sweepCtx, o.sweepInterval)
	}

	return s
}

// CreateClient records a registration.
func (s *Store) CreateClient(ctx context.Context, client *oauth2server.Client) error {
	_, op := s.o11y.Begin(ctx)
	defer op.End()

	if client == nil {
		return oauth2server.ErrNilRecord
	}
	if client.ID == "" {
		return oauth2server.ErrEmptyIdentifier
	}

	s.mu.Lock()
	defer s.mu.Unlock()

	if _, ok := s.clients[client.ID]; ok {
		return oauth2server.ErrClientExists
	}

	s.clients[client.ID] = client.Clone()

	return nil
}

// GetClient reads a registration.
func (s *Store) GetClient(ctx context.Context, clientID string) (*oauth2server.Client, error) {
	_, op := s.o11y.Begin(ctx)
	defer op.End()

	if clientID == "" {
		return nil, oauth2server.ErrEmptyIdentifier
	}

	s.mu.Lock()
	defer s.mu.Unlock()

	client, ok := s.clients[clientID]
	if !ok {
		return nil, oauth2server.ErrNotFound
	}

	if lapsed(client, s.now()) {
		return nil, oauth2server.ErrExpired
	}

	return client.Clone(), nil
}

// DeleteClient removes a registration and revokes every family it issued.
// Absent is not an error.
func (s *Store) DeleteClient(ctx context.Context, clientID string) error {
	_, op := s.o11y.Begin(ctx)
	defer op.End()

	if clientID == "" {
		return oauth2server.ErrEmptyIdentifier
	}

	s.mu.Lock()
	defer s.mu.Unlock()

	s.endClient(clientID, s.now())

	return nil
}

// CreateAuthorizationCode records an issued code.
func (s *Store) CreateAuthorizationCode(ctx context.Context, code *oauth2server.AuthorizationCode) error {
	_, op := s.o11y.Begin(ctx)
	defer op.End()

	if code == nil {
		return oauth2server.ErrNilRecord
	}
	if code.Hash == "" {
		return oauth2server.ErrEmptyIdentifier
	}

	s.mu.Lock()
	defer s.mu.Unlock()

	if _, ok := s.codes[code.Hash]; ok {
		return oauth2server.ErrRecordExists
	}

	if s.familyRevoked(code.FamilyID, s.now()) {
		return oauth2server.ErrFamilyRevoked
	}

	s.codes[code.Hash] = code.Clone()

	return nil
}

// RedeemAuthorizationCode consumes a code and stores the pair issued for it.
//
// The whole method runs under the mutex, issue included, which is what makes
// two concurrent redemptions of one code resolve to exactly one success and
// what leaves no instant at which the code is spent and its pair not yet
// written — the cases the conformance suite exists to hold every
// implementation to.
func (s *Store) RedeemAuthorizationCode(
	ctx context.Context,
	codeHash string,
	issue func(*oauth2server.AuthorizationCode) (*oauth2server.AccessToken, *oauth2server.RefreshToken, error),
) (*oauth2server.AuthorizationCode, error) {
	_, op := s.o11y.Begin(ctx)
	defer op.End()

	if codeHash == "" {
		return nil, oauth2server.ErrEmptyIdentifier
	}
	if issue == nil {
		return nil, oauth2server.ErrNilIssueFunc
	}

	s.mu.Lock()
	defer s.mu.Unlock()

	code, ok := s.codes[codeHash]
	if !ok {
		return nil, oauth2server.ErrNotFound
	}

	// A replay is reported with the record, because the caller's response to it
	// is to revoke what this code issued and it cannot find those without the
	// record. Expiry is checked second: a code that was redeemed and then
	// expired is still a replay, and that is the more actionable answer.
	if !code.RedeemedAt.IsZero() {
		return code.Clone(), oauth2server.ErrAlreadyRedeemed
	}

	now := s.now()

	if !now.Before(code.ExpiresAt) {
		return nil, oauth2server.ErrExpired
	}

	if s.familyRevoked(code.FamilyID, now) {
		return nil, oauth2server.ErrFamilyRevoked
	}

	access, refresh, err := issue(code.Clone())
	if err != nil {
		if stderrors.Is(err, oauth2server.ErrCredentialForfeited) {
			code.RedeemedAt = now
		}

		return nil, err
	}

	if err = s.admit(access, refresh, now); err != nil {
		return nil, err
	}

	code.RedeemedAt = now
	s.access[access.Hash] = access.Clone()
	s.refresh[refresh.Hash] = refresh.Clone()

	return code.Clone(), nil
}

// GetAccessToken reads an access token.
func (s *Store) GetAccessToken(ctx context.Context, hash string) (*oauth2server.AccessToken, error) {
	_, op := s.o11y.Begin(ctx)
	defer op.End()

	if hash == "" {
		return nil, oauth2server.ErrEmptyIdentifier
	}

	s.mu.Lock()
	defer s.mu.Unlock()

	token, ok := s.access[hash]
	if !ok {
		return nil, oauth2server.ErrNotFound
	}

	now := s.now()

	if !token.Active(now) || s.familyRevoked(token.FamilyID, now) {
		return nil, oauth2server.ErrExpired
	}

	// The registration has to still be there. A token outliving its client is
	// a session held by something nobody can authenticate as any more.
	if client, registered := s.clients[token.ClientID]; !registered || lapsed(client, now) {
		return nil, oauth2server.ErrExpired
	}

	return token.Clone(), nil
}

// RevokeAccessToken marks one access token revoked. Absent is not an error.
func (s *Store) RevokeAccessToken(ctx context.Context, hash string) error {
	_, op := s.o11y.Begin(ctx)
	defer op.End()

	if hash == "" {
		return oauth2server.ErrEmptyIdentifier
	}

	s.mu.Lock()
	defer s.mu.Unlock()

	if token, ok := s.access[hash]; ok && token.RevokedAt.IsZero() {
		token.RevokedAt = s.now()
	}

	return nil
}

// RotateRefreshToken consumes a refresh token and stores its successors, under
// the mutex for the reasons RedeemAuthorizationCode gives.
func (s *Store) RotateRefreshToken(
	ctx context.Context,
	tokenHash string,
	issue func(*oauth2server.RefreshToken) (*oauth2server.AccessToken, *oauth2server.RefreshToken, error),
) (*oauth2server.RefreshToken, error) {
	_, op := s.o11y.Begin(ctx)
	defer op.End()

	if tokenHash == "" {
		return nil, oauth2server.ErrEmptyIdentifier
	}
	if issue == nil {
		return nil, oauth2server.ErrNilIssueFunc
	}

	s.mu.Lock()
	defer s.mu.Unlock()

	token, ok := s.refresh[tokenHash]
	if !ok {
		return nil, oauth2server.ErrNotFound
	}

	if !token.RedeemedAt.IsZero() {
		return token.Clone(), oauth2server.ErrAlreadyRedeemed
	}

	now := s.now()

	// A revoked token is reported as expired rather than as a replay. It was
	// never exchanged, so revoking its family a second time would tell the
	// caller a reuse happened when what happened is that somebody signed out.
	if !token.RevokedAt.IsZero() || !now.Before(token.ExpiresAt) {
		return nil, oauth2server.ErrExpired
	}

	if s.familyRevoked(token.FamilyID, now) {
		return nil, oauth2server.ErrFamilyRevoked
	}

	access, refresh, err := issue(token.Clone())
	if err != nil {
		if stderrors.Is(err, oauth2server.ErrCredentialForfeited) {
			token.RedeemedAt = now
		}

		return nil, err
	}

	if err = s.admit(access, refresh, now); err != nil {
		return nil, err
	}

	token.RedeemedAt = now
	s.access[access.Hash] = access.Clone()
	s.refresh[refresh.Hash] = refresh.Clone()

	return token.Clone(), nil
}

// GetRefreshToken reads a refresh token without consuming it.
func (s *Store) GetRefreshToken(ctx context.Context, hash string) (*oauth2server.RefreshToken, error) {
	_, op := s.o11y.Begin(ctx)
	defer op.End()

	if hash == "" {
		return nil, oauth2server.ErrEmptyIdentifier
	}

	s.mu.Lock()
	defer s.mu.Unlock()

	token, ok := s.refresh[hash]
	if !ok {
		return nil, oauth2server.ErrNotFound
	}

	now := s.now()

	// Redeemed is deliberately not a reason to withhold it — see the interface.
	if !token.RevokedAt.IsZero() || !now.Before(token.ExpiresAt) || s.familyRevoked(token.FamilyID, now) {
		return nil, oauth2server.ErrExpired
	}

	return token.Clone(), nil
}

// RevokeFamily revokes every access and refresh token in a family and records
// the family as revoked until the instant given.
func (s *Store) RevokeFamily(ctx context.Context, familyID string, until time.Time) (int64, error) {
	_, op := s.o11y.Begin(ctx)
	defer op.End()

	if familyID == "" {
		return 0, oauth2server.ErrEmptyIdentifier
	}
	if until.IsZero() {
		return 0, oauth2server.ErrZeroDeadline
	}

	s.mu.Lock()
	defer s.mu.Unlock()

	s.recordRevoked(familyID, until)

	return s.revokeTokens(func(family, _ string) bool { return family == familyID }, s.now()), nil
}

// Sweep removes records whose deadlines have passed.
//
// A lapsed registration goes the way DeleteClient takes one, revoking what it
// issued before it is removed, so a lapse is not a quieter way out than a
// deletion.
//
// Revoked-but-unexpired tokens are deliberately kept: a resource server holding
// one is entitled to be told "no" rather than to have its request treated as
// carrying a token nobody ever issued, and the difference shows up in whichever
// log line an operator reads when a user complains that signing out did not
// work.
//
// The horizon is this store's own clock — the same one every read above
// refuses against, so this reclaims exactly the records this store has already
// stopped answering with. WithClock moves it.
func (s *Store) Sweep(ctx context.Context) (int64, error) {
	_, op := s.o11y.Begin(ctx)
	defer op.End()

	s.mu.Lock()
	defer s.mu.Unlock()

	var (
		now   = s.now()
		swept int64
	)

	for id, client := range s.clients {
		if lapsed(client, now) {
			s.endClient(id, now)
			swept++
		}
	}

	maps.DeleteFunc(s.codes, func(_ string, c *oauth2server.AuthorizationCode) bool {
		dead := !now.Before(c.ExpiresAt)
		if dead {
			swept++
		}

		return dead
	})

	maps.DeleteFunc(s.access, func(_ string, t *oauth2server.AccessToken) bool {
		dead := !now.Before(t.ExpiresAt)
		if dead {
			swept++
		}

		return dead
	})

	maps.DeleteFunc(s.refresh, func(_ string, t *oauth2server.RefreshToken) bool {
		dead := !now.Before(t.ExpiresAt)
		if dead {
			swept++
		}

		return dead
	})

	maps.DeleteFunc(s.revoked, func(_ string, until time.Time) bool {
		dead := !now.Before(until)
		if dead {
			swept++
		}

		return dead
	})

	return swept, nil
}

// Close releases nothing. The maps go when the Store does.
func (s *Store) Close() error { return nil }

// Shutdown is Close under the name a do container calls.
func (s *Store) Shutdown(context.Context) error {
	return s.Close()
}

// admit checks the pair an issue function returned before any of it is
// written, so that a refusal leaves nothing behind. Callers hold the mutex.
func (s *Store) admit(access *oauth2server.AccessToken, refresh *oauth2server.RefreshToken, now time.Time) error {
	if access == nil || refresh == nil {
		return oauth2server.ErrNilRecord
	}

	if access.Hash == "" || refresh.Hash == "" || access.FamilyID == "" || refresh.FamilyID == "" {
		return oauth2server.ErrEmptyIdentifier
	}

	if _, taken := s.access[access.Hash]; taken {
		return oauth2server.ErrRecordExists
	}

	if _, taken := s.refresh[refresh.Hash]; taken {
		return oauth2server.ErrRecordExists
	}

	if s.familyRevoked(access.FamilyID, now) || s.familyRevoked(refresh.FamilyID, now) {
		return oauth2server.ErrFamilyRevoked
	}

	return nil
}

// familyRevoked reports whether a family is recorded as revoked at now.
// Callers hold the mutex.
func (s *Store) familyRevoked(familyID string, now time.Time) bool {
	if familyID == "" {
		return false
	}

	until, ok := s.revoked[familyID]

	return ok && now.Before(until)
}

// recordRevoked records a family as revoked until the later of until and
// whatever was already recorded. Callers hold the mutex.
func (s *Store) recordRevoked(familyID string, until time.Time) {
	if familyID == "" {
		return
	}

	if existing, ok := s.revoked[familyID]; !ok || until.After(existing) {
		s.revoked[familyID] = until
	}
}

// revokeTokens marks every live token matching by revoked, reporting how many
// it marked. by is handed each token's family and client. Callers hold the
// mutex.
func (s *Store) revokeTokens(by func(familyID, clientID string) bool, now time.Time) int64 {
	var revoked int64

	for _, token := range s.access {
		if by(token.FamilyID, token.ClientID) && token.RevokedAt.IsZero() {
			token.RevokedAt = now
			revoked++
		}
	}

	for _, token := range s.refresh {
		if by(token.FamilyID, token.ClientID) && token.RevokedAt.IsZero() {
			token.RevokedAt = now
			revoked++
		}
	}

	return revoked
}

// endClient removes a registration and revokes every family it issued, for
// DeleteClient and for a sweep reaching a lapsed one. Callers hold the mutex.
//
// Each family is recorded as revoked until the last expiry among the records
// this store holds for it, which is the last instant anything the family holds
// could be presented: the client is gone, so nothing new can be minted into it.
func (s *Store) endClient(clientID string, now time.Time) {
	delete(s.clients, clientID)

	until := map[string]time.Time{}

	extend := func(familyID string, expiresAt time.Time) {
		if existing, ok := until[familyID]; !ok || expiresAt.After(existing) {
			until[familyID] = expiresAt
		}
	}

	for _, code := range s.codes {
		if code.ClientID == clientID {
			extend(code.FamilyID, code.ExpiresAt)
		}
	}

	for _, token := range s.access {
		if token.ClientID == clientID {
			extend(token.FamilyID, token.ExpiresAt)
		}
	}

	for _, token := range s.refresh {
		if token.ClientID == clientID {
			extend(token.FamilyID, token.ExpiresAt)
		}
	}

	for familyID, deadline := range until {
		s.recordRevoked(familyID, deadline)
	}

	s.revokeTokens(func(_, owner string) bool { return owner == clientID }, now)
}

// lapsed reports whether a registration is past its ExpiresAt. A zero
// ExpiresAt is a registration that does not lapse, which is not the same as one
// that lapsed at the zero time.
func lapsed(client *oauth2server.Client, now time.Time) bool {
	return !client.ExpiresAt.IsZero() && !now.Before(client.ExpiresAt)
}

// now reads the clock at the resolution every stamped time uses, so that a
// record written here and one written by a database store compare the same
// way.
func (s *Store) now() time.Time {
	return s.clock.Now().UTC().Truncate(time.Microsecond)
}

// sweepEvery sweeps on every tick until ctx is done. Ticks come from the
// injected clock, so a synctest bubble advances it without a test double.
func (s *Store) sweepEvery(ctx context.Context, interval time.Duration) {
	ticker := s.clock.NewTicker(interval)
	defer ticker.Stop()

	for {
		select {
		case <-ctx.Done():
			return
		case <-ticker.Chan():
			// Nothing is waiting on this goroutine, and this Sweep cannot fail
			// — the error is in the signature because the interface has a
			// backend that can.
			//nolint:errcheck // this Sweep cannot fail; the error is in the signature because the interface has a backend that can.
			_, _ = s.Sweep(ctx)
		}
	}
}
