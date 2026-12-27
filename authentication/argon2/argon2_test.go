package argon2_test

import (
	"fmt"
	"runtime"
	"strings"
	"testing"

	"github.com/primandproper/primitives-go/v3/authentication/argon2"
	"github.com/primandproper/primitives-go/v3/errors"

	"github.com/shoenig/test"
	"github.com/shoenig/test/must"
)

const (
	examplePassword = "Pa$$w0rdPa$$w0rdPa$$w0rdPa$$w0rd"

	// argon2HashedExamplePassword was minted by v2: one iteration, and a
	// parallelism that came from the host.
	argon2HashedExamplePassword = `$argon2id$v=19$m=65536,t=1,p=2$C+YWiNi21e94acF3ip8UGA$Ru6oL96HZSP7cVcfAbRwOuK9+vwBo/BLhCzOrGrMH0M`

	malformedHash = "       blah blah blah not a valid hash lol           "

	// saltAndKey is a 16-byte salt and a 32-byte key, for hashes that are parsed
	// and never verified.
	saltAndKey = `C+YWiNi21e94acF3ip8UGA$Ru6oL96HZSP7cVcfAbRwOuK9+vwBo/BLhCzOrGrMH0M`
)

func newAuthenticator(tb testing.TB, cfg *argon2.Config) *argon2.Authenticator {
	tb.Helper()

	a, err := argon2.NewAuthenticator(cfg)
	must.NoError(tb, err)
	must.NotNil(tb, a)

	return a
}

// unusableHashes are well-formed hashes recording parameters that must be
// refused before argon2 sees them, by an authenticator at the default cost.
var unusableHashes = map[string]string{
	"zero iterations":      `$argon2id$v=19$m=65536,t=0,p=4$` + saltAndKey,
	"zero parallelism":     `$argon2id$v=19$m=65536,t=3,p=0$` + saltAndKey,
	"memory above ceiling": `$argon2id$v=19$m=1048577,t=1,p=4$` + saltAndKey,
	"largest memory":       `$argon2id$v=19$m=4294967295,t=1,p=4$` + saltAndKey,
	"empty key":            `$argon2id$v=19$m=65536,t=3,p=4$C+YWiNi21e94acF3ip8UGA$`,
}

func TestNewAuthenticator(T *testing.T) {
	T.Parallel()

	T.Run("nil config", func(t *testing.T) {
		t.Parallel()

		a, err := argon2.NewAuthenticator(nil)
		must.ErrorIs(t, err, errors.ErrNilInputParameter)
		test.Nil(t, a)
	})

	T.Run("config below the floor", func(t *testing.T) {
		t.Parallel()

		a, err := argon2.NewAuthenticator(&argon2.Config{MemoryKiB: 32 * 1024, Iterations: 1})
		must.Error(t, err)
		test.Nil(t, a)
	})

	T.Run("does not write to the config", func(t *testing.T) {
		t.Parallel()

		cfg := &argon2.Config{Iterations: 5}
		newAuthenticator(t, cfg)

		test.EqOp(t, argon2.Config{Iterations: 5}, *cfg)
	})
}

func TestAuthenticator_HashPassword(T *testing.T) {
	T.Parallel()

	for name, tc := range map[string]struct {
		prefix string
		cfg    argon2.Config
	}{
		"zero config mints at the defaults": {
			prefix: "$argon2id$v=19$m=65536,t=3,p=4$",
		},
		"explicit values are honored": {
			prefix: "$argon2id$v=19$m=131072,t=4,p=2$",
			cfg:    argon2.Config{MemoryKiB: 128 * 1024, Iterations: 4, Parallelism: 2},
		},
	} {
		T.Run(name, func(t *testing.T) {
			t.Parallel()

			hash, err := newAuthenticator(t, &tc.cfg).HashPassword(t.Context(), examplePassword)
			must.NoError(t, err)
			test.StrHasPrefix(t, tc.prefix, hash)
		})
	}
}

func TestAuthenticator_PasswordMatches(T *testing.T) {
	T.Parallel()

	x := newAuthenticator(T, &argon2.Config{})

	T.Run("matching password returns true for a v2 hash", func(t *testing.T) {
		t.Parallel()

		matches, err := x.PasswordMatches(t.Context(), argon2HashedExamplePassword, examplePassword)
		test.NoError(t, err)
		test.True(t, matches)
	})

	T.Run("non-matching password returns false with no error", func(t *testing.T) {
		t.Parallel()

		matches, err := x.PasswordMatches(t.Context(), argon2HashedExamplePassword, "wrongPassword")
		test.NoError(t, err)
		test.False(t, matches)
	})

	T.Run("malformed hash returns error", func(t *testing.T) {
		t.Parallel()

		matches, err := x.PasswordMatches(t.Context(), malformedHash, examplePassword)
		test.Error(t, err)
		test.False(t, matches)
	})
}

// It is not parallel: the allocation count is process-wide, and parallel tests
// do not resume until the serial ones are done.
//
//nolint:paralleltest // see above.
func TestAuthenticator_PasswordMatches_unusableHash(T *testing.T) {
	x := newAuthenticator(T, &argon2.Config{})

	for name, hash := range unusableHashes {
		T.Run(name, func(t *testing.T) {
			var before, after runtime.MemStats

			runtime.ReadMemStats(&before)

			matches, err := x.PasswordMatches(t.Context(), hash, examplePassword)

			runtime.ReadMemStats(&after)

			test.Error(t, err)
			test.False(t, matches)
			// Even the smallest cost named above is 64 MiB.
			test.Less(t, uint64(8<<20), after.TotalAlloc-before.TotalAlloc)
		})
	}
}

func TestAuthenticator_NeedsRehash(T *testing.T) {
	T.Parallel()

	x := newAuthenticator(T, &argon2.Config{})

	T.Run("a hash it just minted is current", func(t *testing.T) {
		t.Parallel()

		hash, err := x.HashPassword(t.Context(), examplePassword)
		must.NoError(t, err)

		stale, err := x.NeedsRehash(hash)
		must.NoError(t, err)
		test.False(t, stale)
	})

	for name, tc := range map[string]struct {
		hash     string
		expected bool
	}{
		"same parameters":       {hash: `$argon2id$v=19$m=65536,t=3,p=4$` + saltAndKey, expected: false},
		"different memory":      {hash: `$argon2id$v=19$m=65532,t=3,p=4$` + saltAndKey, expected: true},
		"different iterations":  {hash: `$argon2id$v=19$m=65536,t=2,p=4$` + saltAndKey, expected: true},
		"stronger iterations":   {hash: `$argon2id$v=19$m=65536,t=4,p=4$` + saltAndKey, expected: true},
		"different parallelism": {hash: `$argon2id$v=19$m=65536,t=3,p=2$` + saltAndKey, expected: true},
		"different salt length": {hash: `$argon2id$v=19$m=65536,t=3,p=4$AAAAAAAAAAA$Ru6oL96HZSP7cVcfAbRwOuK9+vwBo/BLhCzOrGrMH0M`, expected: true},
		"different key length":  {hash: `$argon2id$v=19$m=65536,t=3,p=4$C+YWiNi21e94acF3ip8UGA$C+YWiNi21e94acF3ip8UGA`, expected: true},
		"different version":     {hash: `$argon2id$v=16$m=65536,t=3,p=4$` + saltAndKey, expected: true},
		"argon2i":               {hash: `$argon2i$v=19$m=65536,t=3,p=4$` + saltAndKey, expected: true},
		"argon2d":               {hash: `$argon2d$v=19$m=65536,t=3,p=4$` + saltAndKey, expected: true},
		"v2 hash":               {hash: argon2HashedExamplePassword, expected: true},
		"memory at the ceiling": {hash: `$argon2id$v=19$m=1048576,t=3,p=4$` + saltAndKey, expected: true},
	} {
		T.Run(name, func(t *testing.T) {
			t.Parallel()

			stale, err := x.NeedsRehash(tc.hash)
			must.NoError(t, err)
			test.EqOp(t, tc.expected, stale)
		})
	}

	for name, hash := range map[string]string{
		"malformed":         malformedHash,
		"empty":             "",
		"not argon2 at all": `$scrypt$v=19$m=65536,t=3,p=4$` + saltAndKey,
		"undecodable salt":  strings.Replace(argon2HashedExamplePassword, "C+YW", "!!!!", 1),
	} {
		T.Run(name+" is an error", func(t *testing.T) {
			t.Parallel()

			stale, err := x.NeedsRehash(hash)
			test.Error(t, err)
			test.False(t, stale)
		})
	}

	for name, hash := range unusableHashes {
		T.Run(name+" is an error", func(t *testing.T) {
			t.Parallel()

			stale, err := x.NeedsRehash(hash)
			test.Error(t, err)
			test.False(t, stale)
		})
	}
}

// NeedsRehash applies the same ceiling as PasswordMatches and hashes nothing, so
// it can probe one that would be gigabytes to verify at.
func TestAuthenticator_memoryCeiling(T *testing.T) {
	T.Parallel()

	for name, tc := range map[string]struct {
		configuredKiB uint32
		ceilingKiB    uint32
	}{
		"1 GiB when the configured memory is small":            {configuredKiB: 64 * 1024, ceilingKiB: 1024 * 1024},
		"four times the configured memory when that is larger": {configuredKiB: 512 * 1024, ceilingKiB: 2 * 1024 * 1024},
	} {
		T.Run(name, func(t *testing.T) {
			t.Parallel()

			x := newAuthenticator(t, &argon2.Config{MemoryKiB: tc.configuredKiB})

			_, err := x.NeedsRehash(fmt.Sprintf(`$argon2id$v=19$m=%d,t=3,p=4$%s`, tc.ceilingKiB, saltAndKey))
			test.NoError(t, err)

			_, err = x.NeedsRehash(fmt.Sprintf(`$argon2id$v=19$m=%d,t=3,p=4$%s`, tc.ceilingKiB+1, saltAndKey))
			test.Error(t, err)
		})
	}

	T.Run("does not overflow", func(t *testing.T) {
		t.Parallel()

		x := newAuthenticator(t, &argon2.Config{MemoryKiB: 1 << 30})

		_, err := x.NeedsRehash(`$argon2id$v=19$m=4294967295,t=3,p=4$` + saltAndKey)
		test.NoError(t, err)
	})
}

func TestAuthenticator_acrossConfigs(T *testing.T) {
	T.Parallel()

	first := newAuthenticator(T, &argon2.Config{})
	second := newAuthenticator(T, &argon2.Config{MemoryKiB: 19 * 1024, Iterations: 2, Parallelism: 1})

	for name, tc := range map[string]struct {
		minter, reader *argon2.Authenticator
	}{
		"second reads first": {minter: first, reader: second},
		"first reads second": {minter: second, reader: first},
	} {
		T.Run(name, func(t *testing.T) {
			t.Parallel()

			hash, err := tc.minter.HashPassword(t.Context(), examplePassword)
			must.NoError(t, err)

			matches, err := tc.reader.PasswordMatches(t.Context(), hash, examplePassword)
			must.NoError(t, err)
			test.True(t, matches)

			stale, err := tc.reader.NeedsRehash(hash)
			must.NoError(t, err)
			test.True(t, stale)
		})
	}
}
