package memory

import (
	"context"
	"sync"
	"sync/atomic"
	"testing"

	"github.com/shoenig/test"
	"github.com/shoenig/test/must"
	"pgregory.net/rapid"
)

// TestProperty_MemoryCache_LoadNeverOutlivesInvalidation checks that an
// invalidation which lands while a read-through load is in flight wins: the load
// may still answer the read that started it, but the value it computed is not
// what the cache holds afterwards, so the next read loads again.
//
// The interleaving is fixed — the loader blocks until the invalidation is done
// — and what varies is everything around it: the key, which of the four ways of
// invalidating it is used, and whether a writer stored a newer value first.
func TestProperty_MemoryCache_LoadNeverOutlivesInvalidation(T *testing.T) {
	T.Parallel()

	// Not the package's shared keyGen: rapid reads a generator's lazily built
	// name without synchronization, so one generator drawn from by two parallel
	// tests is a data race.
	loadKeyGen := rapid.StringMatching(`[ab]{0,3}`)

	rapid.Check(T, func(t *rapid.T) {
		key := loadKeyGen.Draw(t, "key")
		writeFirst := rapid.Bool().Draw(t, "writeFirst")
		invalidation := rapid.SampledFrom([]string{"Delete", "DeleteMany", "DeleteByPrefix", "Flush"}).Draw(t, "invalidation")

		var calls atomic.Int32

		entered := make(chan struct{})
		release := make(chan struct{})
		releaseOnce := sync.OnceFunc(func() { close(release) })

		// Released however the check ends, so a failed assertion does not
		// leave the first load blocked for the life of the test binary.
		defer releaseOnce()

		sut, err := NewInMemoryCache[int](0, WithLoader(func(context.Context, string) (*int, error) {
			n := int(calls.Add(1))
			if n == 1 {
				close(entered)
				<-release
			}

			return &n, nil
		}))
		must.NoError(t, err)

		ctx := t.Context()

		firstDone := make(chan error, 1)

		go func() {
			_, getErr := sut.Get(ctx, key)
			firstDone <- getErr
		}()

		<-entered

		if writeFirst {
			must.NoError(t, sut.Set(ctx, key, new(-1)))
		}

		switch invalidation {
		case "Delete":
			must.NoError(t, sut.Delete(ctx, key))
		case "DeleteMany":
			others := rapid.SliceOfN(loadKeyGen, 0, 3).Draw(t, "others")
			must.NoError(t, sut.DeleteMany(ctx, append(others, key)))
		case "DeleteByPrefix":
			prefix := key[:rapid.IntRange(0, len(key)).Draw(t, "prefixLength")]
			must.NoError(t, sut.DeleteByPrefix(ctx, prefix))
		case "Flush":
			must.NoError(t, sut.Flush(ctx))
		}

		releaseOnce()
		must.NoError(t, <-firstDone)

		got, err := sut.Get(ctx, key)
		must.NoError(t, err)
		must.NotNil(t, got)

		test.EqOp(t, 2, *got, test.Sprintf("the value loaded before the %s was still cached", invalidation))
		test.EqOp(t, 2, calls.Load())
	})
}
