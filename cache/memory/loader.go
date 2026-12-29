package memory

import (
	"context"
	stderrors "errors"
	"strings"
	"sync"

	"github.com/primandproper/primitives-go/v3/cache"
	"github.com/primandproper/primitives-go/v3/errors"
	"github.com/primandproper/primitives-go/v3/observability"
	"github.com/primandproper/primitives-go/v3/panicking"

	"golang.org/x/sync/errgroup"
)

// ErrLoaderTypeMismatch indicates WithLoader was given a loader for a type
// other than the one the cache was built for.
var ErrLoaderTypeMismatch = errors.New("loader type does not match cache type")

// Loader computes the value for a key the cache does not hold.
//
// Returning cache.ErrNotFound means the key genuinely has no value; the caller's
// Get returns cache.ErrNotFound and nothing is stored, so absence is not cached.
// Returning (nil, nil) is a value — a nil *T is stored and served like any
// other, which is how a loader says "the answer is nothing" rather than "there
// is no answer". Any other error is returned to the caller as-is and, again,
// nothing is stored: a failed computation must not become a cached one.
type Loader[T any] func(ctx context.Context, key string) (*T, error)

// WithLoader makes the cache read through to loader: a Get that misses runs the
// loader, stores what it returns, and returns it, and concurrent misses on one
// key produce a single loader call whose result they all share.
//
// Without it the cache only answers for what has been written to it, so every
// caller that misses computes its own value. For a memo in front of an
// expensive computation — an aggregate query, a remote fetch — that turns each
// expiry into a thundering herd, one computation per concurrent reader, which
// is the load the memo was added to remove.
//
// GetMany reads through too, loading its missing keys concurrently. The
// concurrency is the batch's, so a caller handing it a thousand missing keys
// gets a thousand loads in flight; batch size is the caller's to choose, and a
// loader that must not be called that widely should limit itself.
//
// The loader runs on a context detached from the cancellation of whichever
// caller happened to start it, since its result belongs to every caller waiting
// on it and one of them giving up must not cancel the others' computation.
// Values and the surrounding trace carry over; deadlines do not, so a loader
// that needs a time limit has to impose its own. A caller whose own context
// ends first stops waiting and gets that context's error, while the load
// continues for the others.
//
// A loader that panics fails the load rather than the process: every caller
// waiting on it gets an error wrapping a *panicking.PanicError, which carries
// the panic value and the stack, and nothing is stored.
//
// Deleting a key while it is being loaded — by Delete, DeleteMany,
// DeleteByPrefix or Flush — wins over the load. Callers already waiting still
// get what the loader returns, but it is not stored, and a Get that starts after
// the delete runs the loader again.
//
// T is inferred from the loader, so this needs no type argument:
//
//	memory.WithLoader(func(ctx context.Context, key string) (*Stats, error) {
//		return q.aggregate(ctx, key)
//	})
//
// It must match the cache it configures. Because Option carries no type
// parameter, a loader for the wrong type cannot be rejected by the compiler;
// NewInMemoryCache returns ErrLoaderTypeMismatch instead, at construction.
func WithLoader[T any](loader Loader[T]) Option {
	return func(o *options) {
		if loader != nil {
			o.loader = loader
		}
	}
}

// loadToken identifies one run of the loader. It must not be zero-sized:
// distinct zero-sized allocations may share an address, and tokens are compared
// by pointer.
type loadToken struct{ _ byte }

// beginLoad records that a flight for key is about to read, from the cache or
// from the loader, so a delete that lands before the flight ends can disown it.
func (i *Cache[T]) beginLoad(key string) *loadToken {
	token := &loadToken{}

	i.cacheMu.Lock()
	defer i.cacheMu.Unlock()

	i.loads[key] = token

	return token
}

// endLoad drops token's record and retires its flight, unless a delete already
// did both or a newer load has since taken its place.
//
// The flight is forgotten here rather than left for singleflight to retire once
// the function returns. Between the two, a delete would find no token to disown
// while a later Get could still join the flight and be handed the deleted value.
// Doing both under the cache's lock means a flight that has read anything can be
// joined only while a delete can still find it.
func (i *Cache[T]) endLoad(key string, token *loadToken) {
	i.cacheMu.Lock()
	defer i.cacheMu.Unlock()

	if i.loads[key] == token {
		i.disownLoadLocked(key)
	}
}

// storeLoaded stores what a load computed, unless key was deleted while the
// loader ran. The check and the write share one critical section, so a delete
// lands either before both and is honored, or after both and removes the value.
func (i *Cache[T]) storeLoaded(ctx context.Context, key string, token *loadToken, value *T) {
	ctx, op := i.o11y.Begin(ctx, observability.WithValue("name", key))
	defer op.End()

	defer op.Time(ctx, i.clock, i.latencyHist)()

	e := i.newEntry(value, nil)

	i.cacheMu.Lock()
	defer i.cacheMu.Unlock()

	if i.loads[key] == token {
		i.storeLocked(ctx, key, e)
	}
}

// disownLoadLocked detaches any load of key in progress from the cache: its
// result will not be stored, and later misses start a load of their own instead
// of joining it. The caller must already hold the write lock.
//
// Taking the flight group's lock under the cache's is safe because the group
// never holds its own while running a load.
func (i *Cache[T]) disownLoadLocked(key string) {
	if _, ok := i.loads[key]; ok {
		delete(i.loads, key)
		i.flight.Forget(key)
	}
}

// disownLoadsLocked is disownLoadLocked for every load whose key begins with
// prefix. The keys come from the loads rather than the map, since a key being
// loaded is usually one the map does not hold.
func (i *Cache[T]) disownLoadsLocked(prefix string) {
	for key := range i.loads {
		if strings.HasPrefix(key, prefix) {
			i.disownLoadLocked(key)
		}
	}
}

// load resolves key through the loader, collapsing concurrent calls for the
// same key into one.
//
// The flight is joined rather than the value merely recomputed, so N concurrent
// misses cost one computation. The gap this closes is between the read that
// misses and the write that fills: every caller arriving in that window would
// otherwise miss too, and the window is exactly as wide as the computation is
// slow — the more expensive the loader, the more callers pile into it.
func (i *Cache[T]) load(ctx context.Context, key string) (*T, error) {
	loadCtx := context.WithoutCancel(ctx)

	ch := i.flight.DoChan(key, func() (any, error) {
		var value *T

		// Contained here, inside the flight, because nowhere else can be:
		// singleflight re-raises a panic for DoChan callers on a goroutine of
		// its own, past every recover the callers have.
		err := panicking.Contain(func() (runErr error) {
			value, runErr = i.runLoader(loadCtx, key)

			return runErr
		})
		if err != nil {
			return nil, err
		}

		return value, nil
	})

	select {
	case <-ctx.Done():
		return nil, errors.Wrapf(ctx.Err(), "loading %q", key)
	case res := <-ch:
		if res.Err != nil {
			// Passed through unwrapped so a caller's errors.Is(err,
			// cache.ErrNotFound) reads the same whether the miss came from an
			// empty cache or from a loader reporting there is nothing to load.
			if stderrors.Is(res.Err, cache.ErrNotFound) {
				return nil, cache.ErrNotFound
			}

			return nil, errors.Wrapf(res.Err, "loading %q", key)
		}

		value, ok := res.Val.(*T)
		if !ok {
			return nil, errors.Newf("loader for %q returned %T, want *%T", key, res.Val, *new(T))
		}

		return value, nil
	}
}

// runLoader is the body of a flight: it runs the loader for key and stores what
// it returns.
func (i *Cache[T]) runLoader(ctx context.Context, key string) (*T, error) {
	// Before the re-read and not only before the loader: a value read from the
	// cache can be deleted while this flight is still joinable too.
	token := i.beginLoad(key)
	defer i.endLoad(key, token)

	// A flight that started after another one for the same key finished may
	// find the key already filled, so it re-reads before computing. Joiners
	// of a flight already in progress never reach this func at all — they
	// share its result — so this covers only the serial case, which is
	// where a stampede of slow callers lands once the first one returns.
	if e, ok := i.lookup(key); ok && !i.expired(e) {
		return e.value, nil
	}

	i.cacheLoadCounter.Add(ctx, 1)

	value, err := i.loader(ctx, key)
	if err != nil {
		return nil, err
	}

	i.storeLoaded(ctx, key, token, value)

	return value, nil
}

// loadMany resolves the keys a batch read missed, concurrently.
//
// Duplicate keys are not filtered: two loads of one key join the same flight,
// so the deduplication that load already does covers the case for free.
//
// A key the loader reports as absent is omitted, matching GetMany's contract
// that a missing key is a miss. Any other error fails the whole call — a
// partial map indistinguishable from a partial miss is precisely what GetMany's
// callers cannot detect.
func (i *Cache[T]) loadMany(ctx context.Context, keys []string) (map[string]*T, error) {
	var (
		mu     sync.Mutex
		loaded = make(map[string]*T, len(keys))
	)

	group, groupCtx := errgroup.WithContext(ctx)

	for _, key := range keys {
		group.Go(func() error {
			value, err := i.load(groupCtx, key)
			if err != nil {
				if stderrors.Is(err, cache.ErrNotFound) {
					return nil
				}

				return err
			}

			mu.Lock()
			defer mu.Unlock()

			loaded[key] = value

			return nil
		})
	}

	if err := group.Wait(); err != nil {
		return nil, err
	}

	return loaded, nil
}
