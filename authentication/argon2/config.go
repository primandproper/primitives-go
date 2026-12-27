package argon2

import (
	"context"

	"github.com/primandproper/primitives-go/v3/errors"

	validation "github.com/go-ozzo/ozzo-validation/v4"
)

// The defaults are RFC 9106's second recommended profile, the one it gives for
// memory-constrained environments.
const (
	// DefaultMemoryKiB is the memory cost an unset Config.MemoryKiB takes, 64 MiB.
	DefaultMemoryKiB uint32 = 64 * 1024
	// DefaultIterations is the time cost an unset Config.Iterations takes.
	DefaultIterations uint32 = 3
	// DefaultParallelism is the number of lanes an unset Config.Parallelism
	// takes. It is a constant rather than a reading of the host's core count, so
	// that every host in a fleet mints the same parameters.
	DefaultParallelism uint8 = 4
)

// The floor is taken from the argon2id settings in the OWASP Password Storage
// Cheat Sheet:
// https://cheatsheetseries.owasp.org/cheatsheets/Password_Storage_Cheat_Sheet.html
//
// OWASP goes on to list settings that trade still less memory for more
// iterations. They are not accepted here: memory is what makes argon2id
// expensive to attack on a GPU, so no iteration count buys a way below
// floorMemoryKiB.
const (
	// floorMemoryKiB is the least memory accepted at any iteration count, and it
	// needs floorIterations with it.
	floorMemoryKiB  uint32 = 19 * 1024
	floorIterations uint32 = 2
	// floorSinglePassMemoryKiB is the least memory accepted at one iteration.
	floorSinglePassMemoryKiB uint32 = 46 * 1024
)

// Config sets the cost of the hashes an Authenticator mints. The zero value is
// valid and means the defaults. It has no bearing on what an existing hash costs
// to verify, which the hash itself records.
type Config struct {
	// MemoryKiB is the memory cost in KiB, spent per concurrent hash. Zero means
	// DefaultMemoryKiB.
	MemoryKiB uint32 `env:"MEMORY_KIB" json:"memoryKiB,omitempty" yaml:"memoryKiB,omitempty"`
	// Iterations is the time cost. Zero means DefaultIterations.
	Iterations uint32 `env:"ITERATIONS" json:"iterations,omitempty" yaml:"iterations,omitempty"`
	// Parallelism is the number of lanes. Zero means DefaultParallelism.
	Parallelism uint8 `env:"PARALLELISM" json:"parallelism,omitempty" yaml:"parallelism,omitempty"`
}

var _ validation.ValidatableWithContext = (*Config)(nil)

// WithDefaults returns a copy of cfg with every unset field given its default.
// It never modifies cfg.
func (cfg Config) WithDefaults() Config {
	if cfg.MemoryKiB == 0 {
		cfg.MemoryKiB = DefaultMemoryKiB
	}

	if cfg.Iterations == 0 {
		cfg.Iterations = DefaultIterations
	}

	if cfg.Parallelism == 0 {
		cfg.Parallelism = DefaultParallelism
	}

	return cfg
}

// ValidateWithContext refuses a cost below the package's floor, judging cfg with
// its defaults applied. Parallelism has no check of its own: its floor is one,
// and zero means the default.
func (cfg *Config) ValidateWithContext(context.Context) error {
	resolved := cfg.WithDefaults()

	if resolved.MemoryKiB >= floorSinglePassMemoryKiB {
		return nil
	}

	if resolved.MemoryKiB >= floorMemoryKiB && resolved.Iterations >= floorIterations {
		return nil
	}

	return errors.Newf(
		"argon2 cost of %d KiB at %d iteration(s) is too weak: the minimum is %d KiB at 1 iteration, or %d KiB at %d iterations",
		resolved.MemoryKiB, resolved.Iterations,
		floorSinglePassMemoryKiB, floorMemoryKiB, floorIterations,
	)
}
