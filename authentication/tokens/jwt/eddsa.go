package jwt

import (
	"context"
	"crypto/ed25519"
	"time"

	"github.com/primandproper/primitives-go/v3/authentication/tokens"
	"github.com/primandproper/primitives-go/v3/authentication/tokens/internal/keyring"
	platformerrors "github.com/primandproper/primitives-go/v3/errors"
	"github.com/primandproper/primitives-go/v3/observability"

	"github.com/golang-jwt/jwt/v5"
)

const (
	edDSAIssuerName   = "jwt_eddsa_issuer"
	edDSAVerifierName = "jwt_eddsa_verifier"
)

var (
	_ tokens.IssuerVerifier = (*EdDSAIssuer)(nil)
	_ tokens.Verifier       = (*EdDSAVerifier)(nil)
)

type (
	// EdDSAIssuer mints JWTs signed with an Ed25519 private key, and verifies them.
	// It is returned by NewEdDSAIssuer.
	EdDSAIssuer struct {
		o11y observability.Observer
		// ring holds public keys only. Of the private keys, just the current one
		// is kept, in signer.
		ring   *keyring.Ring[ed25519.PublicKey]
		signer *signer
	}

	// EdDSAVerifier verifies the JWTs an EdDSAIssuer mints, holding only public
	// keys. It cannot mint. It is returned by NewEdDSAVerifier.
	EdDSAVerifier struct {
		o11y     observability.Observer
		ring     *keyring.VerifyRing[ed25519.PublicKey]
		issuer   string
		audience string
	}
)

// NewEdDSAIssuer builds a tokens.IssuerVerifier that signs under current and
// verifies under any key in keys.
//
// current has to name one of them. Every key is checked, not only the current
// one, and must be a complete ed25519.PrivateKey rather than its 32-byte seed.
func NewEdDSAIssuer(issuer, audience string, current tokens.KeyID, keys map[tokens.KeyID]ed25519.PrivateKey, opts ...Option) (*EdDSAIssuer, error) {
	o := newOptions(opts)

	ring, err := keyring.New(edDSAIssuerName, current, keys, keyring.PublicKeyOf, o.metricsProvider)
	if err != nil {
		return nil, platformerrors.Wrap(err, "building EdDSA JWT keyring")
	}

	signingKey, err := keyring.ClonePrivateKey(keys[current])
	if err != nil {
		return nil, platformerrors.Wrap(err, "copying current EdDSA JWT key")
	}

	return &EdDSAIssuer{
		ring: ring,
		signer: &signer{
			method:   jwt.SigningMethodEdDSA,
			key:      signingKey,
			keyID:    current,
			issuer:   issuer,
			audience: audience,
		},
		o11y: observability.NewObserver(edDSAIssuerName, o.logger, o.tracerProvider),
	}, nil
}

// NewEdDSAVerifier builds a tokens.Verifier that verifies under any key in keys.
// issuer and audience are the ones the EdDSAIssuer was built with.
func NewEdDSAVerifier(issuer, audience string, keys map[tokens.KeyID]ed25519.PublicKey, opts ...Option) (*EdDSAVerifier, error) {
	o := newOptions(opts)

	ring, err := keyring.NewVerifyRing(edDSAVerifierName, keys, keyring.ClonePublicKey, o.metricsProvider)
	if err != nil {
		return nil, platformerrors.Wrap(err, "building EdDSA JWT keyring")
	}

	return &EdDSAVerifier{
		issuer:   issuer,
		audience: audience,
		ring:     ring,
		o11y:     observability.NewObserver(edDSAVerifierName, o.logger, o.tracerProvider),
	}, nil
}

// IssueToken issues a new JSON web token, on the same terms as Issuer.IssueToken.
func (i *EdDSAIssuer) IssueToken(ctx context.Context, subject string, expiry time.Duration, extraClaims map[string]any) (tokenStr, jti string, err error) {
	_, op := i.o11y.Begin(ctx)
	defer op.End()

	return issueToken(op, i.signer, subject, expiry, extraClaims)
}

// ParseToken parses and verifies a JWT and returns its claims. It accepts what an
// EdDSAVerifier holding the matching public keys does.
func (i *EdDSAIssuer) ParseToken(ctx context.Context, tokenString string) (tokens.Claims, error) {
	ctx, op := i.o11y.Begin(ctx)
	defer op.End()
	defer op.Time(ctx, nil, i.ring.Latency())()

	return parseToken(ctx, op, i.ring.VerifyRing, isEdDSA, i.signer.issuer, i.signer.audience, tokenString)
}

// ParseToken parses and verifies a JWT and returns its claims. A token whose alg
// is anything but EdDSA is rejected.
//
// The key is the one the token's kid header names. A token with no kid, or one
// naming a key that is not held, returns tokens.ErrUnknownKeyID.
func (v *EdDSAVerifier) ParseToken(ctx context.Context, tokenString string) (tokens.Claims, error) {
	ctx, op := v.o11y.Begin(ctx)
	defer op.End()
	defer op.Time(ctx, nil, v.ring.Latency())()

	return parseToken(ctx, op, v.ring, isEdDSA, v.issuer, v.audience, tokenString)
}

// isEdDSA reports whether method is the one the EdDSA types accept.
func isEdDSA(method jwt.SigningMethod) bool {
	_, ok := method.(*jwt.SigningMethodEd25519)
	return ok
}
