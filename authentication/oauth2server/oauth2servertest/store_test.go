package oauth2servertest_test

import (
	"sync"
	"testing"
	"time"

	"github.com/primandproper/primitives-go/v3/authentication/oauth2server"
	"github.com/primandproper/primitives-go/v3/authentication/oauth2server/memory"
	"github.com/primandproper/primitives-go/v3/authentication/oauth2server/oauth2servertest"
	"github.com/primandproper/primitives-go/v3/clock"

	"github.com/shoenig/test"
	"github.com/shoenig/test/must"
)

// storeOnly hides everything but Store's own methods, so the value inside it is
// a conforming store with no Sweep and no Close.
type storeOnly struct {
	oauth2server.Store
}

// sweepCases runs the suite over what wrap makes of a memory store, and returns
// the subtests that asked for a stopped clock, which are the sweep ones.
func sweepCases(t *testing.T, wrap func(*memory.Store) oauth2server.Store) []testing.TB {
	t.Helper()

	var (
		mu    sync.Mutex
		cases []testing.TB
	)

	// The suite's subtests are parallel, so they have finished only once a
	// subtest enclosing them returns.
	t.Run("suite", func(t *testing.T) {
		oauth2servertest.Run(t, func(tb testing.TB, c clock.Clock) oauth2server.Store {
			tb.Helper()

			if time.Since(c.Now()) > time.Minute {
				mu.Lock()
				defer mu.Unlock()

				cases = append(cases, tb)
			}

			return wrap(memory.NewStore(memory.WithClock(c)))
		}, oauth2servertest.WithInstanceLocalState())
	})

	return cases
}

func TestRun_Sweeper(T *testing.T) {
	T.Parallel()

	T.Run("a store that is a Sweeper is swept", func(t *testing.T) {
		t.Parallel()

		cases := sweepCases(t, func(s *memory.Store) oauth2server.Store { return s })
		must.SliceNotEmpty(t, cases)

		for _, tb := range cases {
			test.False(t, tb.Skipped(), test.Sprint(tb.Name()))
		}
	})

	T.Run("a store that is not a Sweeper conforms with its sweep cases skipped", func(t *testing.T) {
		t.Parallel()

		cases := sweepCases(t, func(s *memory.Store) oauth2server.Store { return storeOnly{Store: s} })
		must.SliceNotEmpty(t, cases)

		for _, tb := range cases {
			test.True(t, tb.Skipped(), test.Sprint(tb.Name()))
		}
	})
}
