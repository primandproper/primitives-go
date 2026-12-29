package secrets

import (
	"context"

	"github.com/primandproper/primitives-go/v3/errors"
)

// ErrSecretNotFound is returned when a requested secret does not exist, so a
// missing secret is distinguishable from one whose value is legitimately empty.
var ErrSecretNotFound = errors.New("secret not found")

// ErrNameOutsideScope is returned when a source configured with a prefix or a
// project is asked for a fully qualified name, which would bypass it.
var ErrNameOutsideScope = errors.New("secret name is fully qualified, but the source is bound to a prefix or project")

// SecretSource provides access to secrets.
type SecretSource interface {
	GetSecret(ctx context.Context, name string) (string, error)
	Close() error
}

// SecretWriter stores and removes secrets. It is separate from SecretSource
// and optional: the service providers do not implement it, because a service
// should rarely hold permission to write its own secrets. There is no combined
// interface; a caller that needs to read and write asks for both.
//
// SetSecret creates the secret or overwrites the one already there. An empty
// value is rejected with a wrapped errors.ErrEmptyInputParameter and nothing is
// written: it is not a way to delete, and a caller storing nothing has a bug
// upstream. (SecretSource still admits an empty value, because a source this
// module does not write to, an environment variable for one, can hold one.)
//
// DeleteSecret on a name that is not there returns an error matching
// ErrSecretNotFound.
//
// Neither method logs or traces a value; the name is the only thing observed.
type SecretWriter interface {
	SetSecret(ctx context.Context, name, value string) error
	DeleteSecret(ctx context.Context, name string) error
}
