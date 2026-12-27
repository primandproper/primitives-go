package requestsigning

import (
	"context"
	"net/http"
	"strconv"
	"time"

	platformerrors "github.com/primandproper/primitives-go/v3/errors"
)

// KeyringSigner mints this package's signatures over a keyring it re-reads per
// request. It is exported, and returned by NewSigner, so a caller can depend on
// what it built rather than on the Signer seam.
type KeyringSigner struct {
	keys   KeySource
	cfg    *config
	scheme string
}

var _ Signer = (*KeyringSigner)(nil)

// NewSigner builds this package's Signer: it stamps SignatureHeader and
// TimestampHeader over the request, under every key the source holds.
//
// It mints SchemeV2, which covers the method, host, path and query as well as
// the body, unless WithScheme(SchemeV1) says otherwise.
//
// The keyring is resolved per call rather than captured, so a rotation in the
// secret store reaches the wire without a restart — see NewSecretKeySource for
// what makes that affordable.
//
// Reads WithScheme and WithClock; the other options belong to the verifying
// side and are ignored here.
func NewSigner(keys KeySource, opts ...Option) (*KeyringSigner, error) {
	if keys == nil {
		return nil, ErrNilKeySource
	}

	cfg := newConfig(opts)

	if err := validateSchemes(cfg.schemes); err != nil {
		return nil, err
	}

	if len(cfg.schemes) > 1 {
		return nil, platformerrors.Wrapf(ErrInvalidScheme, "a signer mints one scheme, given %q", cfg.schemes)
	}

	return &KeyringSigner{keys: keys, cfg: cfg, scheme: cfg.schemes[0]}, nil
}

// Scheme returns the scheme this signer mints.
func (s *KeyringSigner) Scheme() string { return s.scheme }

// SignRequest stamps the signature and timestamp headers over req.
//
// Under v2 the method, host, path and query are read as net/http is about to
// send them, so nothing may change them afterwards. httpclient signs last for
// that reason among others.
//
// The timestamp header carries the same value that is inside the signature. It
// is set separately so a receiver can reject a stale request before spending an
// HMAC on it; a receiver must still treat the signature as authoritative, since
// only the copy inside the signed material is covered by the MAC.
func (s *KeyringSigner) SignRequest(ctx context.Context, req *http.Request) error {
	body, err := RequestBody(req)
	if err != nil {
		return platformerrors.Wrap(err, "reading the request body to sign it")
	}

	keyring, err := s.keys.Keyring(ctx)
	if err != nil {
		return platformerrors.Wrap(err, "resolving the signing keyring")
	}

	at := s.cfg.Now().UTC()

	signature, err := s.sign(keyring, req, body, at)
	if err != nil {
		return err
	}

	req.Header.Set(SignatureHeader, signature)
	req.Header.Set(TimestampHeader, strconv.FormatInt(at.Unix(), 10))

	return nil
}

// sign renders the signature header under this signer's scheme.
func (s *KeyringSigner) sign(keyring Keyring, req *http.Request, body []byte, at time.Time) (string, error) {
	if s.scheme == SchemeV1 {
		return Sign(keyring, body, at)
	}

	if len(keyring.Current) == 0 {
		return "", ErrNoSigningKey
	}

	target, err := outboundTarget(req)
	if err != nil {
		return "", platformerrors.Wrap(err, "reading the request target to sign it")
	}

	timestamp := at.Unix()

	return renderSignature(SchemeV2, keyring, timestamp, signingPayloadV2(timestamp, target, body)), nil
}

// validateSchemes reports a selection that is empty or names a scheme this
// package does not have.
func validateSchemes(schemes []string) error {
	if len(schemes) == 0 {
		return platformerrors.Wrap(ErrInvalidScheme, "no scheme given")
	}

	for _, scheme := range schemes {
		if scheme != SchemeV1 && scheme != SchemeV2 {
			return platformerrors.Wrapf(ErrInvalidScheme, "%q", scheme)
		}
	}

	return nil
}
