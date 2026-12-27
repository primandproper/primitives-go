package jwt

import (
	"bytes"
	"context"
	"errors"
	"fmt"
	"strings"
	"time"

	"github.com/primandproper/primitives-go/v3/authentication/tokens"
	"github.com/primandproper/primitives-go/v3/authentication/tokens/internal/keyring"
	platformerrors "github.com/primandproper/primitives-go/v3/errors"
	"github.com/primandproper/primitives-go/v3/identifiers"
	"github.com/primandproper/primitives-go/v3/observability"
	"github.com/primandproper/primitives-go/v3/observability/keys"

	"github.com/golang-jwt/jwt/v5"
)

const (
	name = "jwt_issuer"

	// keyIDHeader is the RFC 7515 header parameter naming the signing key.
	keyIDHeader = "kid"

	// minSigningKeyLength is the shortest key RFC 7518 section 3.2 allows for
	// HS256: as long as the hash it is used with.
	minSigningKeyLength = 32
)

var _ tokens.IssuerVerifier = (*Issuer)(nil)

type (
	// Issuer is the HS256 tokens.IssuerVerifier implementation. It is exported, and
	// returned by NewIssuer, so a caller who has chosen HS256 can depend on that
	// choice rather than on the interface every token format shares.
	Issuer struct {
		o11y     observability.Observer
		ring     *keyring.Ring[[]byte]
		issuer   string
		audience string
	}
)

// NewIssuer builds an HS256 tokens.IssuerVerifier that mints under current
// and verifies under any key in keyset.
//
// current has to name one of them. Every key must be at least 32 bytes, not only
// the current one: HS256 will happily mint and verify tokens under a short or
// zero-length HMAC key, and anyone who guesses it can forge one.
func NewIssuer(issuer, audience string, current tokens.KeyID, keyset tokens.Keyset, opts ...Option) (*Issuer, error) {
	o := newOptions(opts)

	ring, err := keyring.New(name, current, keyset, newKey, o.metricsProvider)
	if err != nil {
		return nil, platformerrors.Wrap(err, "building JWT keyring")
	}

	return &Issuer{
		issuer:   issuer,
		audience: audience,
		ring:     ring,
		o11y:     observability.NewObserver(name, o.logger, o.tracerProvider),
	}, nil
}

// newKey checks one key's length and copies it, so that a caller who clears or
// reuses the slice afterwards does not change what tokens are signed with.
func newKey(material tokens.SigningKey) ([]byte, error) {
	if len(material) == 0 {
		return nil, platformerrors.Wrap(platformerrors.ErrEmptyInputParameter, "JWT signing key")
	}

	if len(material) < minSigningKeyLength {
		return nil, platformerrors.Wrapf(platformerrors.ErrUnrecognizedInputValue,
			"JWT signing key is %d bytes, must be at least %d", len(material), minSigningKeyLength)
	}

	return bytes.Clone(material), nil
}

// IssueToken issues a new JSON web token. The issuer owns the standard claims
// (exp, nbf, iat, aud, iss, sub, jti); callers supply any application-specific
// claims via extraClaims. Passing a reserved-claim key in extraClaims returns
// ErrReservedClaim.
func (i *Issuer) IssueToken(ctx context.Context, subject string, expiry time.Duration, extraClaims map[string]any) (tokenStr, jti string, err error) {
	_, op := i.o11y.Begin(ctx)
	defer op.End()

	key := i.ring.Current()

	return issueToken(op, &signer{
		method:   jwt.SigningMethodHS256,
		key:      key.Material,
		keyID:    key.ID,
		issuer:   i.issuer,
		audience: i.audience,
	}, subject, expiry, extraClaims)
}

// signer is what issueToken needs to know about whoever is minting.
type signer struct {
	method jwt.SigningMethod
	// key is in whichever type method signs with.
	key      any
	keyID    tokens.KeyID
	issuer   string
	audience string
}

// issueToken is IssueToken for every issuer in this package.
func issueToken(op observability.Operation, s *signer, subject string, expiry time.Duration, extraClaims map[string]any) (tokenStr, jti string, err error) {
	if expiry <= 0 {
		expiry = time.Minute * 10
	}

	jti = identifiers.New()

	op.Set(keys.UserIDKey, subject).
		Set("token.issuer", s.issuer).
		Set("token.audience", s.audience).
		Set("token.jti", jti).
		Set("token.ttl", expiry.String())

	claims := jwt.MapClaims{
		"exp": jwt.NewNumericDate(time.Now().Add(expiry).UTC()),           /* expiration time */
		"nbf": jwt.NewNumericDate(time.Now().Add(-1 * time.Minute).UTC()), /* not before */
		"iat": jwt.NewNumericDate(time.Now().UTC()),                       /* issued at */
		"aud": s.audience,                                                 /* audience, i.e. server address */
		"iss": s.issuer,                                                   /* issuer */
		"sub": subject,                                                    /* subject */
		"jti": jti,                                                        /* JWT ID */
	}
	for k, v := range extraClaims {
		if _, reserved := tokens.ReservedClaimKeys[k]; reserved {
			return "", "", fmt.Errorf("%w: %q", tokens.ErrReservedClaim, k)
		}
		claims[k] = v
	}

	op.Set(keyring.IDAttribute, string(s.keyID))

	token := jwt.NewWithClaims(s.method, claims)
	token.Header[keyIDHeader] = string(s.keyID)

	tokenStr, err = token.SignedString(s.key)
	if err != nil {
		return "", "", err
	}

	return tokenStr, jti, nil
}

// ParseToken parses and verifies a JWT and returns its claims.
//
// The key is the one the token's kid header names. A token with no kid, or one
// naming a key that is not held, returns tokens.ErrUnknownKeyID.
func (i *Issuer) ParseToken(ctx context.Context, tokenString string) (tokens.Claims, error) {
	ctx, op := i.o11y.Begin(ctx)
	defer op.End()
	defer op.Time(ctx, nil, i.ring.Latency())()

	return parseToken(ctx, op, i.ring.VerifyRing, isHMAC, i.issuer, i.audience, tokenString)
}

// isHMAC reports whether method is one an Issuer accepts.
func isHMAC(method jwt.SigningMethod) bool {
	_, ok := method.(*jwt.SigningMethodHMAC)
	return ok
}

// parseToken is ParseToken for everything in this package that parses.
//
// accepts reports whether a signing method belongs to the one family the keys in
// ring are for. A token chooses its own alg, so this is what stops one from
// having a public key used as an HMAC secret.
func parseToken[K any](
	ctx context.Context,
	op observability.Operation,
	ring *keyring.VerifyRing[K],
	accepts func(jwt.SigningMethod) bool,
	issuer, audience, tokenString string,
) (tokens.Claims, error) {
	claims, key, err := verifyToken(ring, accepts, issuer, audience, tokenString)
	ring.CountParse(ctx, key, err)

	if key != nil {
		op.Set(keyring.IDAttribute, string(key.ID))
	}

	if err != nil {
		return nil, op.Error(err, "parsing JWT")
	}

	return jwtClaims{inner: claims}, nil
}

// verifyToken returns the key the token named alongside the outcome. The key is
// nil when none was selected, and is returned on failure too.
func verifyToken[K any](
	ring *keyring.VerifyRing[K],
	accepts func(jwt.SigningMethod) bool,
	issuer, audience, tokenString string,
) (jwt.MapClaims, *keyring.Key[K], error) {
	var (
		claims = jwt.MapClaims{}
		key    *keyring.Key[K]
	)

	// base64 decoding skips CR and LF, strict or not, so a token with line breaks
	// added to its signature would otherwise still parse.
	if strings.ContainsAny(tokenString, "\r\n") {
		return nil, nil, platformerrors.Wrap(jwt.ErrTokenMalformed, "token contains a line break")
	}

	_, err := jwt.ParseWithClaims(tokenString, claims, func(token *jwt.Token) (any, error) {
		if !accepts(token.Method) {
			return nil, fmt.Errorf("unexpected signing method: %v", token.Header["alg"])
		}

		keyID, ok := token.Header[keyIDHeader].(string)
		if !ok {
			return nil, tokens.ErrUnknownKeyID
		}

		var err error
		if key, err = ring.Select(tokens.KeyID(keyID)); err != nil {
			return nil, err
		}

		return key.Material, nil
	},
		jwt.WithAudience(audience),
		jwt.WithIssuer(issuer),
		jwt.WithExpirationRequired(),
		// Without this, bits of the signature's last character that decode to
		// nothing are ignored, and one token has several spellings that parse.
		jwt.WithStrictDecoding(),
	)
	if err != nil {
		return nil, key, mapParseError(err)
	}

	return claims, key, nil
}

// mapParseError translates golang-jwt's sentinels to the tokens package's.
//
// The Verifier interface promises provider-independent errors: a refresh flow
// that branches on tokens.ErrTokenExpired must keep working when a deployment
// switches from JWT to PASETO, which the design calls a safe change. Without
// this the JWT issuer returned jwt.ErrTokenExpired and the PASETO issuer
// returned tokens.ErrTokenExpired, so that branch silently stopped matching.
//
// The original error is wrapped, not discarded, so the provider's own detail is
// still there for anyone who wants it.
func mapParseError(err error) error {
	for from, to := range map[error]error{
		jwt.ErrTokenExpired:         tokens.ErrTokenExpired,
		jwt.ErrTokenNotValidYet:     tokens.ErrTokenNotYetValid,
		jwt.ErrTokenInvalidAudience: tokens.ErrInvalidAudience,
		jwt.ErrTokenInvalidIssuer:   tokens.ErrInvalidIssuer,
	} {
		if errors.Is(err, from) {
			return platformerrors.Join(to, err)
		}
	}

	return err
}

// jwtClaims adapts jwt.MapClaims to tokens.Claims.
type jwtClaims struct {
	inner jwt.MapClaims
}

func (c jwtClaims) Subject() string {
	sub, err := c.inner.GetSubject()
	if err != nil {
		return ""
	}
	return sub
}

func (c jwtClaims) JTI() string {
	if s, ok := c.inner["jti"].(string); ok {
		return s
	}
	return ""
}

func (c jwtClaims) ExpiresAt() time.Time {
	exp, err := c.inner.GetExpirationTime()
	if err != nil || exp == nil {
		return time.Time{}
	}
	return exp.UTC()
}

func (c jwtClaims) Get(key string) (any, bool) {
	v, ok := c.inner[key]
	return v, ok
}

func (c jwtClaims) GetString(key string) (string, bool) {
	v, ok := c.inner[key].(string)
	return v, ok
}
