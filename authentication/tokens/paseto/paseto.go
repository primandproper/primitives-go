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
	// Issuer is the PASETO tokens.IssuerVerifier implementation. It is exported,
	// and returned by NewIssuer, so a caller who has chosen PASETO can depend on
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

// NewIssuer builds a PASETO-backed tokens.IssuerVerifier that mints under current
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
func (i *Issuer) IssueToken(ctx context.Context, subject string, expiry time.Duration, extraClaims map[string]any) (tokenStr, jti string, err error) {
	_, op := i.o11y.Begin(ctx)
	defer op.End()

	if expiry <= 0 {
		expiry = time.Minute * 10
	}

	jti = identifiers.New()

	op.Set(keys.UserIDKey, subject).
		Set("token.issuer", i.issuer).
		Set("token.audience", i.audience).
		Set("token.jti", jti).
		Set("token.ttl", expiry.String())

	payload := map[string]any{
		"aud": i.audience,
		"iss": i.issuer,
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

	key := i.ring.Current()
	op.Set(keyring.IDAttribute, string(key.ID))

	token.SetFooter([]byte(key.ID))

	return token.V4Encrypt(key.Material, i.implicit), jti, nil
}

// ParseToken parses and decrypts a PASETO token and returns its claims.
//
// The key is the one the token's footer names. A token with no footer, or one
// naming a key that is not held, returns tokens.ErrUnknownKeyID.
func (i *Issuer) ParseToken(ctx context.Context, providedToken string) (tokens.Claims, error) {
	ctx, op := i.o11y.Begin(ctx)
	defer op.End()
	defer op.Time(ctx, nil, i.ring.Latency())()

	var parsed map[string]any

	key, err := i.selectKey(op, providedToken)
	if err == nil {
		op.Set(keyring.IDAttribute, string(key.ID))
		parsed, err = i.decryptToken(op, key.Material, providedToken)
	}

	i.ring.CountParse(ctx, key, err)

	if err != nil {
		return nil, err
	}

	return pasetoClaims(parsed), nil
}

// selectKey finds the key a token's footer names.
//
// The footer is not authenticated yet, so it is used to choose a key and for
// nothing else. decryptToken authenticates it along with the rest of the token.
func (i *Issuer) selectKey(op observability.Operation, providedToken string) (*keyring.Key[paseto.V4SymmetricKey], error) {
	footer, err := paseto.NewParserWithoutExpiryCheck().UnsafeParseFooter(paseto.V4Local, providedToken)
	if err != nil {
		return nil, op.Error(err, "parsing PASETO token")
	}

	key, err := i.ring.Select(tokens.KeyID(footer))
	if err != nil {
		return nil, op.Error(err, "selecting PASETO token key")
	}

	return key, nil
}

func (i *Issuer) decryptToken(op observability.Operation, key paseto.V4SymmetricKey, providedToken string) (map[string]any, error) {
	// No parser rules: the library's own check only exp by default and report
	// its errors rather than the tokens sentinels.
	token, err := paseto.NewParserWithoutExpiryCheck().ParseV4Local(key, providedToken, i.implicit)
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

	if aud, ok := parsedToken["aud"].(string); !ok || aud != i.audience {
		return nil, op.Error(tokens.ErrInvalidAudience, "validating PASETO token")
	}

	if iss, ok := parsedToken["iss"].(string); !ok || iss != i.issuer {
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
