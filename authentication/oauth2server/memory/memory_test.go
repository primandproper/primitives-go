package memory

import (
	"context"
	"sync"
	"testing"
	"time"

	"github.com/primandproper/primitives-go/v3/authentication/oauth2server"
	"github.com/primandproper/primitives-go/v3/authentication/oauth2server/oauth2servertest"
	"github.com/primandproper/primitives-go/v3/clock"
	loggingnoop "github.com/primandproper/primitives-go/v3/observability/logging/noop"
	tracingnoop "github.com/primandproper/primitives-go/v3/observability/tracing/noop"

	"github.com/shoenig/test"
	"github.com/shoenig/test/must"
	"github.com/shoenig/test/wait"
)

// The conformance suite carries every behavior this store shares with the
// database one. What is left here is what is genuinely this store's own: the
// clock it stamps against, and the sweeper's own goroutine.
func TestStore_Conformance(T *testing.T) {
	T.Parallel()

	oauth2servertest.Run(T, func(tb testing.TB, c clock.Clock) oauth2server.Store {
		tb.Helper()

		s := NewStore(WithClock(c))
		tb.Cleanup(func() { must.NoError(tb, s.Close()) })

		return s
	}, oauth2servertest.WithInstanceLocalState())
}

// fakeClock is a Clock whose time only moves when a test moves it.
type fakeClock struct {
	ticks chan time.Time
	now   time.Time
	mu    sync.Mutex
}

var _ clock.Clock = (*fakeClock)(nil)

func newFakeClock() *fakeClock {
	return &fakeClock{
		now:   time.Date(2026, time.August, 13, 12, 0, 0, 0, time.UTC),
		ticks: make(chan time.Time, 1),
	}
}

func (c *fakeClock) Now() time.Time {
	c.mu.Lock()
	defer c.mu.Unlock()

	return c.now
}

func (c *fakeClock) Since(t time.Time) time.Duration                  { return c.Now().Sub(t) }
func (c *fakeClock) Sleep(ctx context.Context, _ time.Duration) error { return ctx.Err() }
func (c *fakeClock) NewTicker(_ time.Duration) clock.Ticker           { return fakeTicker{c: c} }

func (c *fakeClock) advance(d time.Duration) {
	c.mu.Lock()
	c.now = c.now.Add(d)
	c.mu.Unlock()
}

// tick releases one sweep.
func (c *fakeClock) tick() { c.ticks <- c.Now() }

type fakeTicker struct{ c *fakeClock }

func (t fakeTicker) Chan() <-chan time.Time { return t.c.ticks }
func (t fakeTicker) Stop()                  {}

func TestStore_Clock(T *testing.T) {
	T.Parallel()

	T.Run("expiry is evaluated against the injected clock", func(t *testing.T) {
		t.Parallel()

		ctx := t.Context()
		c := newFakeClock()
		store := NewStore(WithClock(c))

		code := &oauth2server.AuthorizationCode{
			IssuedAt:  c.Now(),
			ExpiresAt: c.Now().Add(time.Minute),
			Hash:      oauth2server.Hash("code"),
			ClientID:  "client",
			Subject:   oauth2server.Subject{ID: "user"},
		}

		must.NoError(t, store.CreateAuthorizationCode(ctx, code))

		c.advance(2 * time.Minute)

		// No sleeping. The deadline is data and the clock is injected, so the
		// case that a real server reaches after sixty seconds is reached here
		// in none.
		_, err := store.RedeemAuthorizationCode(ctx, code.Hash, unreachableIssue(t))
		test.ErrorIs(t, err, oauth2server.ErrExpired)
	})

	T.Run("a nil clock leaves the default in place", func(t *testing.T) {
		t.Parallel()

		store := NewStore(WithClock(nil))
		test.NotNil(t, store.clock)
	})
}

func TestStore_Observability(T *testing.T) {
	T.Parallel()

	T.Run("absent means noop rather than nil", func(t *testing.T) {
		t.Parallel()

		// A store built with no observability at all still has to work. It is
		// the ordinary case for this one: it is the store a test or a
		// single-process deployment reaches for, and neither wires up pillars
		// to get it.
		o := newOptions(nil)
		test.Nil(t, o.logger)
		test.Nil(t, o.tracerProvider)

		store := NewStore()
		test.NoError(t, store.CreateClient(t.Context(), &oauth2server.Client{
			CreatedAt: time.Now().UTC(),
			ID:        "no_observability",
		}))
	})

	T.Run("a supplied logger and tracer provider reach the observer", func(t *testing.T) {
		t.Parallel()

		o := newOptions([]Option{
			WithLogger(loggingnoop.NewLogger()),
			WithTracerProvider(tracingnoop.NewTracerProvider()),
		})

		test.NotNil(t, o.logger)
		test.NotNil(t, o.tracerProvider)

		// And a store built with them behaves the same way, which is what says
		// the options are wiring rather than decoration.
		store := NewStore(WithLogger(loggingnoop.NewLogger()), WithTracerProvider(tracingnoop.NewTracerProvider()))
		test.NoError(t, store.CreateClient(t.Context(), &oauth2server.Client{
			CreatedAt: time.Now().UTC(),
			ID:        "observed",
		}))
	})

	T.Run("a nil option is ignored rather than dereferenced", func(t *testing.T) {
		t.Parallel()

		test.NotNil(t, NewStore(nil))
	})
}

func TestStore_Sweeper(T *testing.T) {
	T.Parallel()

	T.Run("the sweeper removes dead records on a tick", func(t *testing.T) {
		t.Parallel()

		ctx := t.Context()
		c := newFakeClock()
		store := NewStore(WithClock(c), WithSweeper(ctx, time.Minute))

		code := &oauth2server.AuthorizationCode{
			IssuedAt:  c.Now(),
			ExpiresAt: c.Now().Add(time.Minute),
			Hash:      oauth2server.Hash("swept"),
			ClientID:  "client",
			Subject:   oauth2server.Subject{ID: "user"},
		}

		must.NoError(t, store.CreateAuthorizationCode(ctx, code))

		c.advance(2 * time.Minute)
		c.tick()

		// The row is gone rather than merely refused, which is the difference
		// the sweeper exists to make: without it the table grows by one row per
		// login attempt, forever.
		must.Wait(t, wait.InitialSuccess(
			wait.BoolFunc(func() bool {
				store.mu.Lock()
				defer store.mu.Unlock()

				return len(store.codes) == 0
			}),
			wait.Timeout(5*time.Second),
			wait.Gap(time.Millisecond),
		))
	})

	T.Run("the horizon is the injected clock and not the wall clock", func(t *testing.T) {
		t.Parallel()

		ctx := t.Context()
		c := newFakeClock()
		store := NewStore(WithClock(c))

		// Dead by the wall clock and alive by this store's, which is the only
		// arrangement that can tell the two apart. Sweep takes no horizon, so
		// a Sweep reading the wall clock would take this row.
		code := &oauth2server.AuthorizationCode{
			IssuedAt:  c.Now(),
			ExpiresAt: c.Now().Add(time.Minute),
			Hash:      oauth2server.Hash("clocked"),
			ClientID:  "client",
			Subject:   oauth2server.Subject{ID: "user"},
		}

		must.NoError(t, store.CreateAuthorizationCode(ctx, code))

		swept, err := store.Sweep(ctx)
		must.NoError(t, err)
		test.EqOp(t, int64(0), swept)

		got, err := store.RedeemAuthorizationCode(ctx, code.Hash, pairFor(c, "family", time.Hour))
		must.NoError(t, err)
		must.NotNil(t, got)

		// And moving that clock past the deadline is what reclaims it — the
		// same lever, in the other direction. The pair it minted lives an hour
		// and stays.
		c.advance(2 * time.Minute)

		swept, err = store.Sweep(ctx)
		must.NoError(t, err)
		test.EqOp(t, int64(1), swept)
	})

	T.Run("a revoked family is remembered until its deadline and reclaimed after it", func(t *testing.T) {
		t.Parallel()

		ctx := t.Context()
		c := newFakeClock()
		store := NewStore(WithClock(c))

		_, err := store.RevokeFamily(ctx, "doomed", c.Now().Add(time.Hour))
		must.NoError(t, err)

		swept, err := store.Sweep(ctx)
		must.NoError(t, err)
		test.EqOp(t, int64(0), swept)

		// Still refused at the deadline's last instant before it, so a sweep
		// running inside the window cannot reopen the family.
		c.advance(time.Hour - time.Microsecond)
		test.ErrorIs(t, store.CreateAuthorizationCode(ctx, codeIn(c, "doomed")), oauth2server.ErrFamilyRevoked)

		// Past it, nothing the family could hold is live, so the record goes.
		c.advance(time.Microsecond)

		swept, err = store.Sweep(ctx)
		must.NoError(t, err)
		test.EqOp(t, int64(1), swept)

		store.mu.Lock()
		test.MapLen(t, 0, store.revoked)
		store.mu.Unlock()
	})

	T.Run("a later revocation of a family extends its deadline and an earlier one does not shorten it", func(t *testing.T) {
		t.Parallel()

		ctx := t.Context()
		c := newFakeClock()
		store := NewStore(WithClock(c))

		_, err := store.RevokeFamily(ctx, "family", c.Now().Add(time.Hour))
		must.NoError(t, err)
		_, err = store.RevokeFamily(ctx, "family", c.Now().Add(time.Minute))
		must.NoError(t, err)

		c.advance(30 * time.Minute)
		test.ErrorIs(t, store.CreateAuthorizationCode(ctx, codeIn(c, "family")), oauth2server.ErrFamilyRevoked)
	})

	T.Run("a sweep reaching a lapsed registration revokes what it issued", func(t *testing.T) {
		t.Parallel()

		ctx := t.Context()
		c := newFakeClock()
		store := NewStore(WithClock(c))

		must.NoError(t, store.CreateClient(ctx, &oauth2server.Client{
			CreatedAt: c.Now(),
			ExpiresAt: c.Now().Add(time.Minute),
			ID:        "client",
		}))

		code := codeIn(c, "family")
		must.NoError(t, store.CreateAuthorizationCode(ctx, code))

		_, err := store.RedeemAuthorizationCode(ctx, code.Hash, pairFor(c, code.FamilyID, time.Hour))
		must.NoError(t, err)

		c.advance(2 * time.Minute)

		// The registration and the code are removed; the two tokens stay,
		// revoked, for the reason Sweep keeps any revoked token.
		swept, err := store.Sweep(ctx)
		must.NoError(t, err)
		test.EqOp(t, int64(2), swept)

		store.mu.Lock()
		defer store.mu.Unlock()

		test.MapLen(t, 0, store.clients)

		for _, token := range store.refresh {
			test.False(t, token.RevokedAt.IsZero())
		}

		for _, token := range store.access {
			test.False(t, token.RevokedAt.IsZero())
		}

		test.True(t, store.familyRevoked("family", c.Now()))
	})

	T.Run("no sweeper is started without a context or an interval", func(t *testing.T) {
		t.Parallel()

		// Neither of these may start a goroutine on a ticker that panics, which
		// is what a nil-context sweeper would do on its first tick.
		test.NotNil(t, NewStore(WithSweeper(nil, time.Minute))) //nolint:staticcheck // deliberate nil context
		test.NotNil(t, NewStore(WithSweeper(context.Background(), 0)))
	})
}

// unreachableIssue is an issue function for a redemption that has to be refused
// before it is asked for anything.
func unreachableIssue(t *testing.T) func(*oauth2server.AuthorizationCode) (*oauth2server.AccessToken, *oauth2server.RefreshToken, error) {
	t.Helper()

	return func(*oauth2server.AuthorizationCode) (*oauth2server.AccessToken, *oauth2server.RefreshToken, error) {
		t.Error("the issue function was called for a code that should have been refused")

		return nil, nil, oauth2server.ErrNilRecord
	}
}

// pairFor is an issue function minting a pair in family for "client" that
// lives for ttl on c.
func pairFor(
	c *fakeClock,
	family string,
	ttl time.Duration,
) func(*oauth2server.AuthorizationCode) (*oauth2server.AccessToken, *oauth2server.RefreshToken, error) {
	return func(*oauth2server.AuthorizationCode) (*oauth2server.AccessToken, *oauth2server.RefreshToken, error) {
		now := c.Now()

		access := &oauth2server.AccessToken{
			IssuedAt:  now,
			ExpiresAt: now.Add(ttl),
			Hash:      oauth2server.Hash(family + "_access"),
			ClientID:  "client",
			FamilyID:  family,
			Subject:   oauth2server.Subject{ID: "user"},
		}

		refresh := &oauth2server.RefreshToken{
			IssuedAt:       now,
			ExpiresAt:      now.Add(ttl),
			FamilyIssuedAt: now,
			Hash:           oauth2server.Hash(family + "_refresh"),
			ClientID:       "client",
			FamilyID:       family,
			Subject:        oauth2server.Subject{ID: "user"},
		}

		return access, refresh, nil
	}
}

// codeIn builds a code for "client" in family that expires a minute after c's
// now.
func codeIn(c *fakeClock, family string) *oauth2server.AuthorizationCode {
	return &oauth2server.AuthorizationCode{
		IssuedAt:  c.Now(),
		ExpiresAt: c.Now().Add(time.Minute),
		Hash:      oauth2server.Hash(family + "_code"),
		ClientID:  "client",
		FamilyID:  family,
		Subject:   oauth2server.Subject{ID: "user"},
	}
}
