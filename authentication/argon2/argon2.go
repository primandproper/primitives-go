package argon2

import (
	"context"
	stderrors "errors"
	"strings"

	"github.com/primandproper/primitives-go/v3/authentication"
	"github.com/primandproper/primitives-go/v3/errors"
	"github.com/primandproper/primitives-go/v3/observability"

	"github.com/alexedwards/argon2id"
)

var (
	_ authentication.Authenticator = (*Authenticator)(nil)
	_ authentication.Rehasher      = (*Authenticator)(nil)
)

const (
	serviceName = "argon2"

	saltLength uint32 = 16
	keyLength  uint32 = 32

	// A stored hash names the memory its verification allocates, so what it may
	// ask for is capped at the larger of minMemoryCeilingKiB and
	// memoryCeilingFactor times the configured memory.
	minMemoryCeilingKiB uint64 = 1024 * 1024
	memoryCeilingFactor uint64 = 4
)

// Authenticator hashes passwords with argon2id and verifies them.
type Authenticator struct {
	o11y   observability.Observer
	params argon2id.Params
}

// NewAuthenticator returns an Authenticator minting hashes at the cost cfg sets.
// A zero-value Config means the defaults; one weaker than the package's floor is
// an error.
func NewAuthenticator(cfg *Config, opts ...Option) (*Authenticator, error) {
	if cfg == nil {
		return nil, errors.Wrap(errors.ErrNilInputParameter, "argon2 config")
	}

	resolved := cfg.WithDefaults()
	if err := resolved.ValidateWithContext(context.Background()); err != nil {
		return nil, errors.Wrap(err, "validating argon2 config")
	}

	o := newOptions(opts)

	return &Authenticator{
		o11y: observability.NewObserver(serviceName, o.logger, o.tracerProvider),
		params: argon2id.Params{
			Memory:      resolved.MemoryKiB,
			Iterations:  resolved.Iterations,
			Parallelism: resolved.Parallelism,
			SaltLength:  saltLength,
			KeyLength:   keyLength,
		},
	}, nil
}

// HashPassword takes a password and hashes it using argon2.
func (a *Authenticator) HashPassword(ctx context.Context, password string) (string, error) {
	_, op := a.o11y.Begin(ctx, observability.WithValues(observedParams(&a.params)))
	defer op.End()

	return argon2id.CreateHash(password, &a.params)
}

// PasswordMatches reports whether password matches the argon2id-encoded hash.
// A non-match returns (false, nil); only genuine errors (malformed hash,
// runtime failure) populate err.
//
// The hash is verified at the cost it records, not at this Authenticator's. One
// recording parameters argon2 cannot run with, or more memory than the ceiling
// the package documentation describes, is an error.
func (a *Authenticator) PasswordMatches(ctx context.Context, hash, password string) (bool, error) {
	_, op := a.o11y.Begin(ctx)
	defer op.End()

	stored, err := a.decode(hash)
	if err != nil {
		return false, observability.PrepareError(err, op.Span(), "decoding argon2 hashed password")
	}

	op.SetValues(observedParams(stored))

	matches, err := argon2id.ComparePasswordAndHash(password, hash)
	if err != nil {
		return false, observability.PrepareError(err, op.Span(), "comparing argon2 hashed password")
	}

	return matches, nil
}

// NeedsRehash reports whether hash was minted under parameters other than the
// ones this Authenticator mints with: memory, iterations, parallelism, salt
// length, key length, or the argon2 variant or version. Stronger counts as
// different, so lowering a cost marks hashes stale as raising one does.
//
// It hashes nothing. A hash PasswordMatches would refuse as malformed or out of
// bounds is an error here too, except that one naming another argon2 variant or
// version is stale rather than malformed.
func (a *Authenticator) NeedsRehash(hash string) (bool, error) {
	stored, err := a.decode(hash)

	switch {
	case err == nil:
		return *stored != a.params, nil
	case stderrors.Is(err, argon2id.ErrIncompatibleVersion):
		return true, nil
	case stderrors.Is(err, argon2id.ErrIncompatibleVariant) && namesOtherVariant(hash):
		return true, nil
	default:
		return false, errors.Wrap(err, "decoding argon2 hashed password")
	}
}

// namesOtherVariant reports whether hash is labeled as argon2i or argon2d.
// argon2id.DecodeHash reports any label but its own as an incompatible variant,
// including one that names no argon2 at all.
func namesOtherVariant(hash string) bool {
	return strings.HasPrefix(hash, "$argon2i$") || strings.HasPrefix(hash, "$argon2d$")
}

// decode reads the parameters out of hash, refusing any that would panic
// x/crypto's argon2 or have it allocate more than the ceiling. The argon2id
// library checks neither, so this has to run before every comparison.
func (a *Authenticator) decode(hash string) (*argon2id.Params, error) {
	stored, _, _, err := argon2id.DecodeHash(hash)
	if err != nil {
		return nil, err
	}

	if stored.Iterations == 0 {
		return nil, errors.New("argon2 hash records zero iterations")
	}

	if stored.Parallelism == 0 {
		return nil, errors.New("argon2 hash records zero parallelism")
	}

	if stored.KeyLength == 0 {
		return nil, errors.New("argon2 hash has an empty key")
	}

	ceiling := max(minMemoryCeilingKiB, memoryCeilingFactor*uint64(a.params.Memory))
	if uint64(stored.Memory) > ceiling {
		return nil, errors.Newf("argon2 hash records %d KiB of memory, above the ceiling of %d KiB", stored.Memory, ceiling)
	}

	return stored, nil
}

func observedParams(params *argon2id.Params) map[string]any {
	return map[string]any{
		"argon2.memory":      params.Memory,
		"argon2.iterations":  params.Iterations,
		"argon2.parallelism": params.Parallelism,
		"argon2.key_length":  params.KeyLength,
	}
}
