package cache

import (
	"context"
	stderrors "errors"
	"strings"
	"testing"
	"time"

	"github.com/primandproper/primitives-go/v3/authentication/webauthn"
	"github.com/primandproper/primitives-go/v3/authentication/webauthn/webauthntest"
	"github.com/primandproper/primitives-go/v3/cache"
	"github.com/primandproper/primitives-go/v3/cache/memory"
	cachemock "github.com/primandproper/primitives-go/v3/cache/mock"
	platformerrors "github.com/primandproper/primitives-go/v3/errors"
	loggingnoop "github.com/primandproper/primitives-go/v3/observability/logging/noop"
	tracingnoop "github.com/primandproper/primitives-go/v3/observability/tracing/noop"

	"github.com/go-webauthn/webauthn/protocol"
	"github.com/shoenig/test"
	"github.com/shoenig/test/must"
)

func TestSessionStore_Conformance(T *testing.T) {
	T.Parallel()

	// The deviation is declared rather than worked around: Consume here is a
	// read followed by a removal, so the case that proves one ceremony goes to
	// one consumer is skipped by name instead of passing by luck.
	webauthntest.Run(T, func(tb testing.TB) webauthn.SessionStore {
		tb.Helper()

		store, err := NewSessionStore(newTestCache(tb))
		must.NoError(tb, err)

		return store
	}, webauthntest.WithRacyConsume())
}

func TestNewSessionStore(T *testing.T) {
	T.Parallel()

	T.Run("builds a store over a cache", func(t *testing.T) {
		t.Parallel()

		store, err := NewSessionStore(newTestCache(t),
			WithLogger(loggingnoop.NewLogger()),
			WithTracerProvider(tracingnoop.NewTracerProvider()))
		must.NoError(t, err)
		must.NotNil(t, store)
	})

	T.Run("refuses a nil cache", func(t *testing.T) {
		t.Parallel()

		// There is no default. Which cache this is decides whether the store
		// works across replicas at all, so it cannot be inferred.
		store, err := NewSessionStore(nil)
		test.ErrorIs(t, err, ErrNilCache)
		test.ErrorIs(t, err, platformerrors.ErrNilInputParameter)
		test.Nil(t, store)
	})

	T.Run("ignores a nil option", func(t *testing.T) {
		t.Parallel()

		store, err := NewSessionStore(newTestCache(t), nil)
		must.NoError(t, err)
		must.NotNil(t, store)
	})
}

func TestSessionStore_Save(T *testing.T) {
	T.Parallel()

	T.Run("writes under the ceremony's own challenge", func(t *testing.T) {
		t.Parallel()

		c := newTestCache(t)
		store, err := NewSessionStore(c)
		must.NoError(t, err)

		challenge := newChallenge(t)
		must.NoError(t, store.Save(t.Context(), testSession(challenge), time.Minute))

		// Keyed by the prefix and the challenge and nothing else, which is what
		// lets a Finish on another replica find it from what the client echoes
		// back. The prefix is spelled out because changing it orphans every
		// ceremony in flight.
		entry, getErr := c.Get(t.Context(), "webauthn:ceremony:"+challenge)
		must.NoError(t, getErr)
		must.NotNil(t, entry)
		test.EqOp(t, challenge, entry.Challenge)
	})

	T.Run("reports a cache that refuses the write", func(t *testing.T) {
		t.Parallel()

		store, err := NewSessionStore(&failingCache{Cache: newTestCache(t), setErr: errBoom})
		must.NoError(t, err)

		test.ErrorIs(t, store.Save(t.Context(), testSession(newChallenge(t)), time.Minute), errBoom)
	})

	T.Run("stores nothing for an unusable ceremony", func(t *testing.T) {
		t.Parallel()

		c := &recordingCache{Cache: newTestCache(t)}
		store, err := NewSessionStore(c)
		must.NoError(t, err)

		ctx := t.Context()

		test.ErrorIs(t, store.Save(ctx, nil, time.Minute), webauthn.ErrNilSession)
		test.ErrorIs(t, store.Save(ctx, &webauthn.SessionData{}, time.Minute), webauthn.ErrChallengeRequired)
		test.ErrorIs(t, store.Save(ctx, testSession(newChallenge(t)), 0), webauthn.ErrNonPositiveTTL)

		kindless := testSession(newChallenge(t))
		kindless.Ceremony = ""
		test.ErrorIs(t, store.Save(ctx, kindless, time.Minute), webauthn.ErrUnknownCeremony)

		test.SliceEmpty(t, c.sets)
	})
}

// The memory cache the rest of these tests use never serializes, so what a
// networked provider does to a session is asked of the codec directly. The
// library's half and this module's half both have to survive it.
func TestSessionStore_codec(T *testing.T) {
	T.Parallel()

	T.Run("the default codec keeps the whole session", func(t *testing.T) {
		t.Parallel()

		codec := cache.NewDefaultCodec[webauthn.SessionData]()
		want := testSession("encoded")

		encoded, err := codec.Encode(want)
		must.NoError(t, err)

		got, err := codec.Decode(encoded)
		must.NoError(t, err)

		test.EqOp(t, want.Ceremony, got.Ceremony)
		test.EqOp(t, want.Challenge, got.Challenge)
		test.EqOp(t, want.RelyingPartyID, got.RelyingPartyID)
		test.Eq(t, want.UserID, got.UserID)
		test.Eq(t, want.AllowedCredentialIDs, got.AllowedCredentialIDs)
		test.EqOp(t, want.UserVerification, got.UserVerification)
		test.True(t, want.Expires.Equal(got.Expires),
			test.Sprintf("encoded %v, decoded %v", want.Expires, got.Expires))
	})
}

func TestSessionStore_Consume(T *testing.T) {
	T.Parallel()

	T.Run("removes what it hands back", func(t *testing.T) {
		t.Parallel()

		c := newTestCache(t)
		store, err := NewSessionStore(c)
		must.NoError(t, err)

		ctx := t.Context()
		challenge := newChallenge(t)
		must.NoError(t, store.Save(ctx, testSession(challenge), time.Minute))

		session, consumeErr := store.Consume(ctx, challenge)
		must.NoError(t, consumeErr)
		test.EqOp(t, challenge, session.Challenge)

		// The entry is gone from the cache itself, not merely from this
		// store's answer: a replay a moment later has nothing to find.
		_, getErr := c.Get(ctx, keyPrefix+challenge)
		test.ErrorIs(t, getErr, cache.ErrNotFound)
	})

	T.Run("reports a cache outage as an outage", func(t *testing.T) {
		t.Parallel()

		store, err := NewSessionStore(&failingCache{Cache: newTestCache(t), getErr: errBoom})
		must.NoError(t, err)

		// Not folded into ErrSessionNotFound. A cache that is down would
		// otherwise report every ceremony as never begun, which reads as a
		// client bug rather than as the outage it is.
		session, consumeErr := store.Consume(t.Context(), newChallenge(t))
		test.ErrorIs(t, consumeErr, errBoom)
		test.False(t, stderrors.Is(consumeErr, webauthn.ErrSessionNotFound))
		test.Nil(t, session)
	})

	T.Run("refuses the ceremony when the removal fails", func(t *testing.T) {
		t.Parallel()

		c := newTestCache(t)
		store, err := NewSessionStore(&failingCache{Cache: c, deleteErr: errBoom})
		must.NoError(t, err)

		ctx := t.Context()
		challenge := newChallenge(t)
		must.NoError(t, store.Save(ctx, testSession(challenge), time.Minute))

		// A ceremony this store cannot remove is a challenge that could be
		// answered again, and the only thing that prevents that is refusing the
		// ceremony. The user retries; the replay does not.
		session, consumeErr := store.Consume(ctx, challenge)
		test.ErrorIs(t, consumeErr, errBoom)
		test.Nil(t, session)
	})

	// A provider that answers a miss with a nil value and a nil error would
	// otherwise hand the caller a nil session to dereference.
	T.Run("answers a nil entry as an absent one", func(t *testing.T) {
		t.Parallel()

		store, err := NewSessionStore(&nilCache{Cache: newTestCache(t)})
		must.NoError(t, err)

		session, consumeErr := store.Consume(t.Context(), newChallenge(t))
		test.ErrorIs(t, consumeErr, webauthn.ErrSessionNotFound)
		test.Nil(t, session)
	})

	T.Run("refuses an empty challenge rather than looking one up", func(t *testing.T) {
		t.Parallel()

		store, err := NewSessionStore(newTestCache(t))
		must.NoError(t, err)

		_, consumeErr := store.Consume(t.Context(), "")
		test.ErrorIs(t, consumeErr, webauthn.ErrChallengeRequired)
	})

	T.Run("touches only prefixed keys", func(t *testing.T) {
		t.Parallel()

		c := &recordingCache{Cache: newTestCache(t)}
		store, err := NewSessionStore(c)
		must.NoError(t, err)

		ctx := t.Context()
		challenge := newChallenge(t)
		must.NoError(t, store.Save(ctx, testSession(challenge), time.Minute))

		_, err = store.Consume(ctx, challenge)
		must.NoError(t, err)

		want := []string{"webauthn:ceremony:" + challenge}
		test.Eq(t, want, c.sets)
		test.Eq(t, want, c.gets)
		test.Eq(t, want, c.deletes)
	})

	T.Run("answers a malformed challenge without touching the cache", func(t *testing.T) {
		t.Parallel()

		valid := newChallenge(t)

		for name, challenge := range map[string]string{
			"another component's key": "ratelimit:203.0.113.7",
			"one character short":     valid[:len(valid)-1],
			"one character long":      valid + "A",
			"padded":                  valid + "=",
			"standard alphabet":       "+/" + valid[2:],
			"not base64 at all":       strings.Repeat("!", len(valid)),
			// The decoder skips newlines, so this decodes, to 31 bytes.
			"embedded newline": strings.Repeat("A", len(valid)-1) + "\n",
		} {
			t.Run(name, func(t *testing.T) {
				t.Parallel()

				c := &recordingCache{Cache: newTestCache(t)}
				store, err := NewSessionStore(c)
				must.NoError(t, err)

				session, consumeErr := store.Consume(t.Context(), challenge)
				test.ErrorIs(t, consumeErr, webauthn.ErrSessionNotFound)
				test.Nil(t, session)
				test.SliceEmpty(t, c.gets)
				test.SliceEmpty(t, c.deletes)
			})
		}
	})

	T.Run("leaves another component's entry alone", func(t *testing.T) {
		t.Parallel()

		// Two typed views of one keyspace, which is what two redis caches with
		// no namespace are.
		shared := map[string][]byte{}
		sessions := &sharedCache[webauthn.SessionData]{entries: shared, codec: cache.NewDefaultCodec[webauthn.SessionData]()}
		counters := &sharedCache[counter]{entries: shared, codec: cache.NewDefaultCodec[counter]()}

		ctx := t.Context()
		challenge := newChallenge(t)
		must.NoError(t, counters.Set(ctx, challenge, &counter{Count: 7}))

		// The hazard is real: the foreign entry reads as a session, no error.
		foreign, err := sessions.Get(ctx, challenge)
		must.NoError(t, err)
		must.EqOp(t, "", foreign.Challenge)

		c := &recordingCache{Cache: sessions}
		store, err := NewSessionStore(c)
		must.NoError(t, err)

		_, err = store.Consume(ctx, challenge)
		test.ErrorIs(t, err, webauthn.ErrSessionNotFound)
		test.SliceNotContains(t, c.gets, challenge)
		test.SliceEmpty(t, c.deletes)

		kept, err := counters.Get(ctx, challenge)
		must.NoError(t, err)
		test.EqOp(t, 7, kept.Count)
	})

	T.Run("does not delete a session for another challenge", func(t *testing.T) {
		t.Parallel()

		ctx := t.Context()
		challenge := newChallenge(t)

		for name, stored := range map[string]*webauthn.SessionData{
			"another ceremony":     testSession(newChallenge(t)),
			"not a session at all": {},
		} {
			t.Run(name, func(t *testing.T) {
				t.Parallel()

				c := &recordingCache{Cache: newTestCache(t)}
				must.NoError(t, c.Set(ctx, keyPrefix+challenge, stored))

				store, err := NewSessionStore(c)
				must.NoError(t, err)

				session, consumeErr := store.Consume(ctx, challenge)
				test.ErrorIs(t, consumeErr, webauthn.ErrSessionNotFound)
				test.Nil(t, session)
				test.SliceEmpty(t, c.deletes)
			})
		}
	})
}

func TestSessionStore_Close(T *testing.T) {
	T.Parallel()

	T.Run("closes a cache it owns", func(t *testing.T) {
		t.Parallel()

		c := &cachemock.CacheMock[webauthn.SessionData]{CloseFunc: func() error { return errBoom }}
		store, err := NewSessionStore(c, WithOwnedCache())
		must.NoError(t, err)

		test.ErrorIs(t, store.Close(), errBoom)

		c.CloseFunc = func() error { return nil }
		test.NoError(t, store.Close())
		test.SliceLen(t, 2, c.CloseCalls())
	})

	T.Run("leaves a cache it was lent alone", func(t *testing.T) {
		t.Parallel()

		c := &cachemock.CacheMock[webauthn.SessionData]{}
		store, err := NewSessionStore(c)
		must.NoError(t, err)

		test.NoError(t, store.Close())
		test.SliceEmpty(t, c.CloseCalls())
	})
}

// errBoom is the failure the cache doubles below inject.
var errBoom = platformerrors.New("cache is having a day")

// failingCache fails whichever operation it was given an error for, and defers
// to the real cache for the rest.
type failingCache struct {
	cache.Cache[webauthn.SessionData]

	setErr    error
	getErr    error
	deleteErr error
}

func (c *failingCache) Set(
	ctx context.Context,
	key string,
	value *webauthn.SessionData,
	opts ...cache.WriteOption,
) error {
	if c.setErr != nil {
		return c.setErr
	}

	return c.Cache.Set(ctx, key, value, opts...)
}

func (c *failingCache) Get(ctx context.Context, key string) (*webauthn.SessionData, error) {
	if c.getErr != nil {
		return nil, c.getErr
	}

	return c.Cache.Get(ctx, key)
}

func (c *failingCache) Delete(ctx context.Context, key string) error {
	if c.deleteErr != nil {
		return c.deleteErr
	}

	return c.Cache.Delete(ctx, key)
}

// nilCache reports a miss the way a provider that returns no error might.
type nilCache struct {
	cache.Cache[webauthn.SessionData]
}

func (c *nilCache) Get(context.Context, string) (*webauthn.SessionData, error) {
	return nil, nil
}

// recordingCache notes the key of every operation the store performs. It is not
// safe for concurrent use.
type recordingCache struct {
	cache.Cache[webauthn.SessionData]

	sets    []string
	gets    []string
	deletes []string
}

func (c *recordingCache) Set(
	ctx context.Context,
	key string,
	value *webauthn.SessionData,
	opts ...cache.WriteOption,
) error {
	c.sets = append(c.sets, key)

	return c.Cache.Set(ctx, key, value, opts...)
}

func (c *recordingCache) Get(ctx context.Context, key string) (*webauthn.SessionData, error) {
	c.gets = append(c.gets, key)

	return c.Cache.Get(ctx, key)
}

func (c *recordingCache) Delete(ctx context.Context, key string) error {
	c.deletes = append(c.deletes, key)

	return c.Cache.Delete(ctx, key)
}

// counter stands in for a value some other component caches.
type counter struct {
	Count int
}

// sharedCache is a serializing cache over a map the test owns, so that caches
// of two types can share one keyspace the way they do on a networked provider.
type sharedCache[T any] struct {
	cache.Cache[T]

	entries map[string][]byte
	codec   cache.Codec[T]
}

func (c *sharedCache[T]) Set(_ context.Context, key string, value *T, _ ...cache.WriteOption) error {
	encoded, err := c.codec.Encode(value)
	if err != nil {
		return err
	}

	c.entries[key] = encoded

	return nil
}

func (c *sharedCache[T]) Get(_ context.Context, key string) (*T, error) {
	encoded, ok := c.entries[key]
	if !ok {
		return nil, cache.ErrNotFound
	}

	return c.codec.Decode(encoded)
}

func (c *sharedCache[T]) Delete(_ context.Context, key string) error {
	delete(c.entries, key)

	return nil
}

// newChallenge is a challenge as a Begin issues one.
func newChallenge(tb testing.TB) string {
	tb.Helper()

	challenge, err := protocol.CreateChallenge()
	must.NoError(tb, err)

	return challenge.String()
}

// newTestCache is a memory cache, which is what this store is for in tests and
// only in tests: a memory cache is per-process, so two replicas do not share a
// ceremony.
func newTestCache(tb testing.TB) cache.Cache[webauthn.SessionData] {
	tb.Helper()

	c, err := memory.NewInMemoryCache[webauthn.SessionData](time.Minute)
	must.NoError(tb, err)
	tb.Cleanup(func() { _ = c.Close() })

	return c
}

// testSession is one ceremony's worth of state.
func testSession(challenge string) *webauthn.SessionData {
	return &webauthn.SessionData{
		Challenge:            challenge,
		RelyingPartyID:       "example.com",
		UserID:               []byte("user-handle"),
		AllowedCredentialIDs: [][]byte{[]byte("credential-one")},
		UserVerification:     protocol.VerificationPreferred,
		Expires:              time.Now().UTC().Add(time.Minute),
		Ceremony:             webauthn.CeremonyLogin,
	}
}
