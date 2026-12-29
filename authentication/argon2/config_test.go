package argon2_test

import (
	"testing"

	"github.com/primandproper/primitives-go/v3/authentication/argon2"

	"github.com/shoenig/test"
	"github.com/shoenig/test/must"
)

func TestConfig_WithDefaults(T *testing.T) {
	T.Parallel()

	T.Run("zero value", func(t *testing.T) {
		t.Parallel()

		test.EqOp(t, argon2.Config{MemoryKiB: 65536, Iterations: 3, Parallelism: 4}, argon2.Config{}.WithDefaults())
	})

	T.Run("keeps what is set", func(t *testing.T) {
		t.Parallel()

		cfg := argon2.Config{MemoryKiB: 1, Iterations: 1, Parallelism: 1}

		test.EqOp(t, cfg, cfg.WithDefaults())
	})
}

func TestConfig_ValidateWithContext(T *testing.T) {
	T.Parallel()

	for name, cfg := range map[string]argon2.Config{
		"zero value":                       {},
		"46 MiB at one iteration":          {MemoryKiB: 46 * 1024, Iterations: 1},
		"19 MiB at two iterations":         {MemoryKiB: 19 * 1024, Iterations: 2},
		"19 MiB at the default iterations": {MemoryKiB: 19 * 1024},
		"one lane":                         {Parallelism: 1},
		"zero parallelism":                 {MemoryKiB: 46 * 1024, Iterations: 1, Parallelism: 0},
		"far above the defaults":           {MemoryKiB: 1024 * 1024, Iterations: 10, Parallelism: 255},
	} {
		T.Run("accepts "+name, func(t *testing.T) {
			t.Parallel()

			test.NoError(t, cfg.ValidateWithContext(t.Context()))
		})
	}

	for name, cfg := range map[string]argon2.Config{
		"32 MiB at one iteration":                    {MemoryKiB: 32 * 1024, Iterations: 1},
		"one KiB under 46 MiB at one iteration":      {MemoryKiB: 46*1024 - 1, Iterations: 1},
		"16 MiB at two iterations":                   {MemoryKiB: 16 * 1024, Iterations: 2},
		"one KiB under 19 MiB at two iterations":     {MemoryKiB: 19*1024 - 1, Iterations: 2},
		"8 MiB at ten iterations":                    {MemoryKiB: 8 * 1024, Iterations: 10},
		"8 MiB, which more lanes do not make up for": {MemoryKiB: 8 * 1024, Parallelism: 255},
	} {
		T.Run("rejects "+name, func(t *testing.T) {
			t.Parallel()

			test.Error(t, cfg.ValidateWithContext(t.Context()))
		})
	}

	T.Run("the error names the offending values and the minimums", func(t *testing.T) {
		t.Parallel()

		cfg := argon2.Config{MemoryKiB: 32 * 1024, Iterations: 1}

		err := cfg.ValidateWithContext(t.Context())
		must.Error(t, err)

		for _, want := range []string{"32768 KiB at 1 iteration", "47104 KiB at 1 iteration", "19456 KiB at 2 iterations"} {
			test.StrContains(t, err.Error(), want)
		}
	})
}
