package paseto

import (
	"context"
	"crypto/ed25519"
	"time"

	"github.com/primandproper/primitives-go/v3/authentication/tokens"
	"github.com/primandproper/primitives-go/v3/authentication/tokens/internal/keyring"
	platformerrors "github.com/primandproper/primitives-go/v3/errors"
	"github.com/primandproper/primitives-go/v3/observability"

	"aidanwoods.dev/go-paseto"
)

const (
	publicIssuerName   = "paseto_public_issuer"
	publicVerifierName = "paseto_public_verifier"
)

var (
	_ tokens.IssuerVerifier = (*PublicIssuer)(nil)
	_ tokens.Verifier       = (*PublicVerifier)(nil)
)

type (
	// PublicIssuer mints v4.public tokens, signed with an Ed25519 private key, and
	// verifies them. It is returned by NewPublicIssuer.
	PublicIssuer struct {
		o11y observability.Observer
		// ring holds public keys only. Of the private keys, just the current one
		// is kept, in signingKey.
		ring       *keyring.Ring[paseto.V4AsymmetricPublicKey]
		issuer     string
		audience   string
		signingKey paseto.V4AsymmetricSecretKey
		implicit   []byte
	}

	// PublicVerifier verifies the tokens a PublicIssuer mints, holding only public
	// keys. It cannot mint. It is returned by NewPublicVerifier.
	PublicVerifier struct {
		o11y     observability.Observer
		ring     *keyring.VerifyRing[paseto.V4AsymmetricPublicKey]
		issuer   string
		audience string
		implicit []byte
	}
)

// NewPublicIssuer builds a tokens.IssuerVerifier that signs under current and
// verifies under any key in keys.
//
// current has to name one of them. Every key is checked, not only the current
// one, and must be a complete ed25519.PrivateKey rather than its 32-byte seed.
func NewPublicIssuer(issuer, audience string, current tokens.KeyID, keys map[tokens.KeyID]ed25519.PrivateKey, opts ...Option) (*PublicIssuer, error) {
	o := newOptions(opts)

	ring, err := keyring.New(publicIssuerName, current, keys, publicKeyOf, o.metricsProvider)
	if err != nil {
		return nil, platformerrors.Wrap(err, "building PASETO v4.public keyring")
	}

	// The library keeps the slice it is given, so it gets a copy.
	material, err := keyring.ClonePrivateKey(keys[current])
	if err != nil {
		return nil, platformerrors.Wrap(err, "copying current PASETO v4.public key")
	}

	// As in newKey, the library returns a random key beside an error.
	signingKey, err := paseto.NewV4AsymmetricSecretKeyFromEd25519(material)
	if err != nil {
		return nil, platformerrors.Wrap(err, "building PASETO v4.public secret key")
	}

	return &PublicIssuer{
		issuer:     issuer,
		audience:   audience,
		implicit:   implicitAssertion(issuer, audience),
		ring:       ring,
		signingKey: signingKey,
		o11y:       observability.NewObserver(publicIssuerName, o.logger, o.tracerProvider),
	}, nil
}

// NewPublicVerifier builds a tokens.Verifier that verifies under any key in keys.
// issuer and audience are the ones the PublicIssuer was built with; a token
// minted under any others does not authenticate.
func NewPublicVerifier(issuer, audience string, keys map[tokens.KeyID]ed25519.PublicKey, opts ...Option) (*PublicVerifier, error) {
	o := newOptions(opts)

	ring, err := keyring.NewVerifyRing(publicVerifierName, keys, newPublicKey, o.metricsProvider)
	if err != nil {
		return nil, platformerrors.Wrap(err, "building PASETO v4.public keyring")
	}

	return &PublicVerifier{
		issuer:   issuer,
		audience: audience,
		implicit: implicitAssertion(issuer, audience),
		ring:     ring,
		o11y:     observability.NewObserver(publicVerifierName, o.logger, o.tracerProvider),
	}, nil
}

// newPublicKey checks and copies one public key, and converts it to the library's
// type.
func newPublicKey(material ed25519.PublicKey) (paseto.V4AsymmetricPublicKey, error) {
	material, err := keyring.ClonePublicKey(material)
	if err != nil {
		return paseto.V4AsymmetricPublicKey{}, err
	}

	// As in newKey, the library returns a random key beside an error.
	key, err := paseto.NewV4AsymmetricPublicKeyFromEd25519(material)
	if err != nil {
		return paseto.V4AsymmetricPublicKey{}, platformerrors.Wrap(err, "building PASETO v4.public public key")
	}

	return key, nil
}

// publicKeyOf checks one private key and returns its public half.
func publicKeyOf(material ed25519.PrivateKey) (paseto.V4AsymmetricPublicKey, error) {
	public, err := keyring.PublicKeyOf(material)
	if err != nil {
		return paseto.V4AsymmetricPublicKey{}, err
	}

	return newPublicKey(public)
}

// IssueToken issues a new v4.public token, on the same terms as Issuer.IssueToken.
func (i *PublicIssuer) IssueToken(ctx context.Context, subject string, expiry time.Duration, extraClaims map[string]any) (tokenStr, jti string, err error) {
	_, op := i.o11y.Begin(ctx)
	defer op.End()

	token, jti, err := newToken(op, i.ring.Current().ID, i.issuer, i.audience, subject, expiry, extraClaims)
	if err != nil {
		return "", "", err
	}

	return token.V4Sign(i.signingKey, i.implicit), jti, nil
}

// ParseToken parses and verifies a v4.public token and returns its claims. It
// accepts what a PublicVerifier holding the matching public keys does.
func (i *PublicIssuer) ParseToken(ctx context.Context, providedToken string) (tokens.Claims, error) {
	ctx, op := i.o11y.Begin(ctx)
	defer op.End()
	defer op.Time(ctx, nil, i.ring.Latency())()

	return parseToken(ctx, op, i.ring.VerifyRing, paseto.V4Public, paseto.Parser.ParseV4Public, i.implicit, i.issuer, i.audience, providedToken)
}

// ParseToken parses and verifies a v4.public token and returns its claims. A token
// of any other version or purpose is rejected.
//
// The key is the one the token's footer names. A token with no footer, or one
// naming a key that is not held, returns tokens.ErrUnknownKeyID.
func (v *PublicVerifier) ParseToken(ctx context.Context, providedToken string) (tokens.Claims, error) {
	ctx, op := v.o11y.Begin(ctx)
	defer op.End()
	defer op.Time(ctx, nil, v.ring.Latency())()

	return parseToken(ctx, op, v.ring, paseto.V4Public, paseto.Parser.ParseV4Public, v.implicit, v.issuer, v.audience, providedToken)
}
