package paseto

import (
	"context"
	"encoding/json"
	"fmt"
	"strconv"
	"time"

	"github.com/primandproper/primitives-go/v3/authentication/tokens"
	"github.com/primandproper/primitives-go/v3/authentication/tokens/internal/keyring"
	platformerrors "github.com/primandproper/primitives-go/v3/errors"
	"github.com/primandproper/primitives-go/v3/identifiers"
	"github.com/primandproper/primitives-go/v3/observability"
	"github.com/primandproper/primitives-go/v3/observability/keys"

	"aidanwoods.dev/go-paseto"
)

const (
	name = "paseto_issuer"

	// signingKeyLength is what v4.local takes, and is fixed by the protocol
	// rather than chosen here.
	signingKeyLength = 32
)

var _ tokens.IssuerVerifier = (*Issuer)(nil)

type (
	// Issuer is the v4.local tokens.IssuerVerifier implementation. It is exported,
	// and returned by NewIssuer, so a caller who has chosen v4.local can depend on
	// that choice rather than on the interface every token format shares.
	Issuer struct {
		o11y     observability.Observer
		ring     *keyring.Ring[paseto.V4SymmetricKey]
		issuer   string
		audience string

		// implicit is the implicit assertion every token is minted and parsed
		// under; see implicitAssertion.
		implicit []byte
	}
)

// NewIssuer builds a v4.local tokens.IssuerVerifier that mints under current
// and parses under any key in keyset.
//
// current has to name one of them. Every key must be exactly 32 bytes, not only
// the current one, because that is what a v4.local key is, and a startup mistake
// belongs at startup rather than in the first request that needed the key.
func NewIssuer(issuer, audience string, current tokens.KeyID, keyset tokens.Keyset, opts ...Option) (*Issuer, error) {
	o := newOptions(opts)

	ring, err := keyring.New(name, current, keyset, newKey, o.metricsProvider)
	if err != nil {
		return nil, platformerrors.Wrap(err, "building PASETO keyring")
	}

	return &Issuer{
		issuer:   issuer,
		audience: audience,
		implicit: implicitAssertion(issuer, audience),
		ring:     ring,
		o11y:     observability.NewObserver(name, o.logger, o.tracerProvider),
	}, nil
}

// newKey checks one key's length and converts it to the library's type.
func newKey(material tokens.SigningKey) (paseto.V4SymmetricKey, error) {
	if len(material) == 0 {
		return paseto.V4SymmetricKey{}, platformerrors.Wrap(platformerrors.ErrEmptyInputParameter, "PASETO signing key")
	}

	if len(material) != signingKeyLength {
		return paseto.V4SymmetricKey{}, platformerrors.Wrapf(platformerrors.ErrUnrecognizedInputValue,
			"PASETO signing key is %d bytes, must be %d", len(material), signingKeyLength)
	}

	// On error the library returns a random key beside it, which would mint
	// tokens nothing else can read. Never use the key without checking.
	key, err := paseto.V4SymmetricKeyFromBytes(material)
	if err != nil {
		return paseto.V4SymmetricKey{}, platformerrors.Wrap(err, "building PASETO signing key")
	}

	return key, nil
}

// implicitAssertion encodes the issuer and audience as the data v4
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
func (i *Issuer) IssueToken(ctx context.Context, subject string, expiry time.Duration, extraClaims map[string]any) (tokenStr, jti string, err error) {
	_, op := i.o11y.Begin(ctx)
	defer op.End()

	key := i.ring.Current()

	token, jti, err := newToken(op, key.ID, i.issuer, i.audience, subject, expiry, extraClaims)
	if err != nil {
		return "", "", err
	}

	return token.V4Encrypt(key.Material, i.implicit), jti, nil
}

// newToken builds the claims and footer of a token, ready to be sealed. Every
// issuer in this package mints through it.
func newToken(
	op observability.Operation,
	keyID tokens.KeyID,
	issuer, audience, subject string,
	expiry time.Duration,
	extraClaims map[string]any,
) (token *paseto.Token, jti string, err error) {
	if expiry <= 0 {
		expiry = time.Minute * 10
	}

	jti = identifiers.New()

	op.Set(keys.UserIDKey, subject).
		Set("token.issuer", issuer).
		Set("token.audience", audience).
		Set("token.jti", jti).
		Set("token.ttl", expiry.String())

	payload := map[string]any{
		"aud": audience,
		"iss": issuer,
		"jti": jti,
		"sub": subject,
		"iat": time.Now().UTC(),
		"exp": time.Now().Add(expiry).UTC(),
		"nbf": time.Now().Add(-1 * time.Minute).UTC(),
	}
	for k, v := range extraClaims {
		if _, reserved := tokens.ReservedClaimKeys[k]; reserved {
			return nil, "", fmt.Errorf("%w: %q", tokens.ErrReservedClaim, k)
		}
		payload[k] = v
	}

	built := paseto.NewToken()
	for k, v := range payload {
		if err = built.Set(k, v); err != nil {
			return nil, "", fmt.Errorf("encoding token claims: %w", err)
		}
	}

	op.Set(keyring.IDAttribute, string(keyID))

	built.SetFooter([]byte(keyID))

	return &built, jti, nil
}

// ParseToken parses and decrypts a PASETO token and returns its claims.
//
// The key is the one the token's footer names. A token with no footer, or one
// naming a key that is not held, returns tokens.ErrUnknownKeyID.
func (i *Issuer) ParseToken(ctx context.Context, providedToken string) (tokens.Claims, error) {
	ctx, op := i.o11y.Begin(ctx)
	defer op.End()
	defer op.Time(ctx, nil, i.ring.Latency())()

	return parseToken(ctx, op, i.ring.VerifyRing, paseto.V4Local, paseto.Parser.ParseV4Local, i.implicit, i.issuer, i.audience, providedToken)
}

// parseToken is ParseToken for everything in this package that parses.
//
// protocol is the only one accepted, and open is the library's method for
// authenticating a token of it.
func parseToken[K any](
	ctx context.Context,
	op observability.Operation,
	ring *keyring.VerifyRing[K],
	protocol paseto.Protocol,
	open func(paseto.Parser, K, string, []byte) (*paseto.Token, error),
	implicit []byte,
	issuer, audience, providedToken string,
) (tokens.Claims, error) {
	var parsed map[string]any

	key, err := selectKey(op, ring, protocol, providedToken)
	if err == nil {
		op.Set(keyring.IDAttribute, string(key.ID))

		// No parser rules: the library's own check only exp by default and report
		// its errors rather than the tokens sentinels.
		var token *paseto.Token
		if token, err = open(paseto.NewParserWithoutExpiryCheck(), key.Material, providedToken, implicit); err != nil {
			err = op.Error(err, "parsing PASETO token")
		} else {
			parsed, err = validateToken(op, token, issuer, audience)
		}
	}

	ring.CountParse(ctx, key, err)

	if err != nil {
		return nil, err
	}

	return pasetoClaims(parsed), nil
}

// selectKey finds the key a token's footer names.
//
// The footer is not authenticated yet, so it is used to choose a key and for
// nothing else. parseToken authenticates it along with the rest of the token.
func selectKey[K any](
	op observability.Operation,
	ring *keyring.VerifyRing[K],
	protocol paseto.Protocol,
	providedToken string,
) (*keyring.Key[K], error) {
	footer, err := paseto.NewParserWithoutExpiryCheck().UnsafeParseFooter(protocol, providedToken)
	if err != nil {
		return nil, op.Error(err, "parsing PASETO token")
	}

	key, err := ring.Select(tokens.KeyID(footer))
	if err != nil {
		return nil, op.Error(err, "selecting PASETO token key")
	}

	return key, nil
}

// validateToken decodes an authenticated token's claims and checks the
// registered ones.
func validateToken(op observability.Operation, token *paseto.Token, issuer, audience string) (map[string]any, error) {
	// Not token.Claims(), which panics on a claim that is valid JSON but does
	// not fit a Go value, such as the number 1e999.
	var parsedToken map[string]any
	if err := json.Unmarshal(token.ClaimsJSON(), &parsedToken); err != nil {
		return nil, op.Error(err, "decoding PASETO token claims")
	}

	// Parsing without rules is authentication only — it does NOT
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

	if aud, ok := parsedToken["aud"].(string); !ok || aud != audience {
		return nil, op.Error(tokens.ErrInvalidAudience, "validating PASETO token")
	}

	if iss, ok := parsedToken["iss"].(string); !ok || iss != issuer {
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
