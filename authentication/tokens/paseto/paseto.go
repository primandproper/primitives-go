package paseto

import (
	"context"
	"encoding/json"
	"fmt"
	"strconv"
	"time"

	"github.com/primandproper/primitives-go/v3/authentication/tokens"
	platformerrors "github.com/primandproper/primitives-go/v3/errors"
	"github.com/primandproper/primitives-go/v3/identifiers"
	"github.com/primandproper/primitives-go/v3/observability"
	"github.com/primandproper/primitives-go/v3/observability/keys"

	"aidanwoods.dev/go-paseto"
)

const (
	name = "paseto_signer"

	// signingKeyLength is what v4.local takes, and is fixed by the protocol
	// rather than chosen here.
	signingKeyLength = 32
)

var _ tokens.Issuer = (*Signer)(nil)

type (
	// Signer is the PASETO tokens.Issuer implementation. It is exported, and
	// returned by NewSigner, so a caller who has chosen PASETO can depend on that
	// choice rather than on the interface every token format shares.
	Signer struct {
		o11y     observability.Observer
		issuer   string
		audience string

		// implicit is the implicit assertion every token is minted and parsed
		// under; see implicitAssertion.
		implicit   []byte
		signingKey paseto.V4SymmetricKey
	}
)

// NewSigner builds a PASETO-backed tokens.Issuer.
//
// An empty signingKey is rejected: a zero-length key is not a secret, and the
// tokens minted under one are forgeable by anyone who notices.
//
// Any other length is rejected too, because a v4.local key is exactly 32 bytes,
// and a startup mistake belongs at startup rather than in the first request that
// needed a token.
func NewSigner(issuer, audience string, signingKey []byte, opts ...Option) (*Signer, error) {
	if len(signingKey) == 0 {
		return nil, platformerrors.Wrap(platformerrors.ErrEmptyInputParameter, "PASETO signing key")
	}

	if len(signingKey) != signingKeyLength {
		return nil, platformerrors.Wrapf(platformerrors.ErrUnrecognizedInputValue,
			"PASETO signing key is %d bytes, must be %d", len(signingKey), signingKeyLength)
	}

	// On error the library returns a random key beside it, which would mint
	// tokens nothing else can read. Never use the key without checking.
	key, err := paseto.V4SymmetricKeyFromBytes(signingKey)
	if err != nil {
		return nil, platformerrors.Wrap(err, "building PASETO signing key")
	}

	o := newOptions(opts)

	s := &Signer{
		issuer:     issuer,
		audience:   audience,
		implicit:   implicitAssertion(issuer, audience),
		signingKey: key,
		o11y:       observability.NewObserver(name, o.logger, o.tracerProvider),
	}

	return s, nil
}

// implicitAssertion encodes the issuer and audience as the data v4.local
// authenticates without carrying it in the token.
//
// Each part is prefixed with its length in bytes so the two cannot run together:
// without that, issuer "ab" with audience "c" and issuer "a" with audience "bc"
// would authenticate each other's tokens.
//
// This is wire format. Changing it invalidates every outstanding token.
func implicitAssertion(issuer, audience string) []byte {
	var out []byte
	for _, part := range []string{issuer, audience} {
		out = strconv.AppendInt(out, int64(len(part)), 10)
		out = append(out, ':')
		out = append(out, part...)
	}

	return out
}

// IssueToken issues a new PASETO token. The issuer owns the standard claims
// (exp, nbf, iat, aud, iss, sub, jti); callers supply any application-specific
// claims via extraClaims. Passing a reserved-claim key in extraClaims returns
// ErrReservedClaim.
func (s *Signer) IssueToken(ctx context.Context, subject string, expiry time.Duration, extraClaims map[string]any) (tokenStr, jti string, err error) {
	_, op := s.o11y.Begin(ctx)
	defer op.End()

	if expiry <= 0 {
		expiry = time.Minute * 10
	}

	jti = identifiers.New()

	op.Set(keys.UserIDKey, subject).
		Set("token.issuer", s.issuer).
		Set("token.audience", s.audience).
		Set("token.jti", jti).
		Set("token.ttl", expiry.String())

	payload := map[string]any{
		"aud": s.audience,
		"iss": s.issuer,
		"jti": jti,
		"sub": subject,
		"iat": time.Now().UTC(),
		"exp": time.Now().Add(expiry).UTC(),
		"nbf": time.Now().Add(-1 * time.Minute).UTC(),
	}
	for k, v := range extraClaims {
		if _, reserved := tokens.ReservedClaimKeys[k]; reserved {
			return "", "", fmt.Errorf("%w: %q", tokens.ErrReservedClaim, k)
		}
		payload[k] = v
	}

	token := paseto.NewToken()
	for k, v := range payload {
		if err = token.Set(k, v); err != nil {
			return "", "", fmt.Errorf("encoding token claims: %w", err)
		}
	}

	return token.V4Encrypt(s.signingKey, s.implicit), jti, nil
}

// ParseToken parses and decrypts a PASETO token and returns its claims.
func (s *Signer) ParseToken(ctx context.Context, providedToken string) (tokens.Claims, error) {
	_, op := s.o11y.Begin(ctx)
	defer op.End()

	parsed, err := s.decryptToken(op, providedToken)
	if err != nil {
		return nil, err
	}

	return pasetoClaims(parsed), nil
}

func (s *Signer) decryptToken(op observability.Operation, providedToken string) (map[string]any, error) {
	// No parser rules: the library's own check only exp by default and report
	// its errors rather than the tokens sentinels.
	token, err := paseto.NewParserWithoutExpiryCheck().ParseV4Local(s.signingKey, providedToken, s.implicit)
	if err != nil {
		return nil, op.Error(err, "parsing PASETO token")
	}

	// Not token.Claims(), which panics on a claim that is valid JSON but does
	// not fit a Go value, such as the number 1e999.
	var parsedToken map[string]any
	if err = json.Unmarshal(token.ClaimsJSON(), &parsedToken); err != nil {
		return nil, op.Error(err, "decoding PASETO token claims")
	}

	// Parsing without rules is authenticated decryption only — it does NOT
	// validate registered claims. Validate them explicitly so an expired,
	// not-yet-valid, or wrong-audience token is rejected, matching the JWT
	// backend's behavior.
	now := time.Now().UTC()

	exp, hasExp := claimTime(parsedToken, "exp")
	if !hasExp {
		return nil, op.Error(tokens.ErrTokenExpired, "validating PASETO token: missing exp claim")
	}
	if now.After(exp) {
		return nil, op.Error(tokens.ErrTokenExpired, "validating PASETO token")
	}

	if nbf, ok := claimTime(parsedToken, "nbf"); ok && now.Before(nbf) {
		return nil, op.Error(tokens.ErrTokenNotYetValid, "validating PASETO token")
	}

	if aud, ok := parsedToken["aud"].(string); !ok || aud != s.audience {
		return nil, op.Error(tokens.ErrInvalidAudience, "validating PASETO token")
	}

	if iss, ok := parsedToken["iss"].(string); !ok || iss != s.issuer {
		return nil, op.Error(tokens.ErrInvalidIssuer, "validating PASETO token")
	}

	return parsedToken, nil
}

// claimTime extracts a time-valued claim, which PASETO carries as an RFC 3339
// string.
func claimTime(claims map[string]any, key string) (time.Time, bool) {
	v, ok := claims[key].(string)
	if !ok {
		return time.Time{}, false
	}

	t, err := time.Parse(time.RFC3339Nano, v)
	if err != nil {
		return time.Time{}, false
	}

	return t.UTC(), true
}

// pasetoClaims adapts a PASETO payload map to tokens.Claims.
type pasetoClaims map[string]any

func (c pasetoClaims) Subject() string {
	if s, ok := c["sub"].(string); ok {
		return s
	}
	return ""
}

func (c pasetoClaims) JTI() string {
	if s, ok := c["jti"].(string); ok {
		return s
	}
	return ""
}

func (c pasetoClaims) ExpiresAt() time.Time {
	if exp, ok := claimTime(c, "exp"); ok {
		return exp
	}
	return time.Time{}
}

func (c pasetoClaims) Get(key string) (any, bool) {
	v, ok := c[key]
	return v, ok
}

func (c pasetoClaims) GetString(key string) (string, bool) {
	v, ok := c[key].(string)
	return v, ok
}
