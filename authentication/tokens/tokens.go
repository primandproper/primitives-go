package tokens

import (
	"context"
	"time"

	platformerrors "github.com/primandproper/primitives-go/v3/errors"
)

// ErrReservedClaim indicates that a caller passed a JWT registered-claim key in extraClaims.
// Reserved claim keys (iss, sub, aud, exp, nbf, iat, jti) are owned by the issuer and cannot
// be overridden by callers.
var ErrReservedClaim = platformerrors.New("reserved claim key in extraClaims")

// Sentinel errors returned by ParseToken implementations when a token decodes
// and authenticates but fails claim validation. Backends should return these
// (or library equivalents that wrap the same conditions) so callers can branch
// on the reason consistently regardless of which Verifier is configured.
var (
	// ErrTokenExpired indicates the token's "exp" claim is in the past.
	ErrTokenExpired = platformerrors.New("token is expired")
	// ErrTokenNotYetValid indicates the token's "nbf" claim is in the future.
	ErrTokenNotYetValid = platformerrors.New("token is not yet valid")
	// ErrInvalidAudience indicates the token's "aud" claim does not match the verifier's audience.
	ErrInvalidAudience = platformerrors.New("token audience is not valid")
	// ErrInvalidIssuer indicates the token's "iss" claim does not match the issuer.
	ErrInvalidIssuer = platformerrors.New("token issuer is not valid")
)

// ErrUnknownKeyID is returned by ParseToken when a token names no key, or names
// one the Verifier does not hold. The other keys are not tried.
//
// After a rotation it usually means a key was retired while tokens minted under
// it were still in use. It says nothing about the token being genuine: the key
// ID is read before anything is authenticated, because it is what selects the
// key to authenticate with. The ID itself is left out of the error for that
// reason, since it is whatever the caller sent.
var ErrUnknownKeyID = platformerrors.New("token names a key that is not in the keyset")

// ReservedClaimKeys is the set of JWT registered claim names (RFC 7519) the issuer owns.
// Callers MUST NOT include these in extraClaims passed to IssueToken.
var ReservedClaimKeys = map[string]struct{}{
	"iss": {},
	"sub": {},
	"aud": {},
	"exp": {},
	"nbf": {},
	"iat": {},
	"jti": {},
}

// Claims is the parsed claim set from a token. Implementations expose
// issuer-owned registered claims via typed accessors (Subject, JTI,
// ExpiresAt) and any application-specific claims via Get / GetString.
//
// Callers that need claims not surfaced by the typed accessors look them
// up by name, e.g. claims.GetString("account_id").
type Claims interface {
	// Subject returns the "sub" claim.
	Subject() string
	// JTI returns the "jti" claim.
	JTI() string
	// ExpiresAt returns the "exp" claim as a UTC time. Zero if unset.
	ExpiresAt() time.Time
	// Get returns the raw value for key and whether it was present.
	Get(key string) (any, bool)
	// GetString returns the string value for key and whether it was
	// present AND a string. Missing keys and non-string values both
	// return ("", false).
	GetString(key string) (string, bool)
}

type (
	// KeyID names one key within a Keyset. It travels in the clear in every
	// token, so it identifies a key without revealing anything about it: use a
	// short opaque label like "k1" or a date stamp, never key material and never
	// something the key material can be derived from.
	//
	// It must be valid UTF-8, because a JWT header is JSON.
	//
	// A key ID must not be reused for different material while tokens naming it
	// are outstanding. It is how a token says which key verifies it, so reusing
	// one does not rotate a keyset, it breaks those tokens.
	KeyID string

	// SigningKey is secret key material used to mint and verify tokens. It is a
	// named type over []byte so that dependency-injection lookups resolve it
	// distinctly and cannot collide with an arbitrary []byte value registered
	// in the same container.
	SigningKey []byte

	// Keyset is every key tokens may be verified under, by ID. It is the shape
	// key material arrives in from a secret store and from dependency injection,
	// and it is a named type for the same reason SigningKey is.
	//
	// It carries no notion of which key is current, because that belongs with
	// the configuration that names it rather than with the material.
	Keyset map[KeyID]SigningKey
)

// Issuer mints authentication tokens. Implementations own the standard
// registered claims (sub, jti, iat, nbf, exp, aud, iss); callers supply any
// application-specific claims via extraClaims and read them back through the
// Claims a Verifier returns.
type Issuer interface {
	IssueToken(ctx context.Context, subject string, expiry time.Duration, extraClaims map[string]any) (tokenStr, jti string, err error)
}

// Verifier checks tokens and cannot mint them. It is what a service that only
// accepts tokens should depend on.
type Verifier interface {
	ParseToken(ctx context.Context, token string) (Claims, error)
}

// IssuerVerifier both mints tokens and checks them.
type IssuerVerifier interface {
	Issuer
	Verifier
}
