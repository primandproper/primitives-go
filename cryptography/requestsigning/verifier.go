package requestsigning

import (
	"context"
	"net/http"
	"strings"

	platformerrors "github.com/primandproper/primitives-go/v3/errors"
)

// KeyringVerifier checks this package's signatures against a keyring it re-reads
// per request. It is exported, and returned by NewVerifier, so a caller can
// depend on what it built rather than on the Verifier seam.
type KeyringVerifier struct {
	keys KeySource
	cfg  *config
}

var _ Verifier = (*KeyringVerifier)(nil)

// NewVerifier builds this package's Verifier: it checks the SignatureHeader
// value against the request under every key the source holds.
//
// It accepts SchemeV2 only, unless WithScheme says otherwise. A v2 signature is
// good for one method, host, path, query and body. The host it is checked
// against is the one the caller sent, so a service that shares its key with
// another should say which hosts are its own with WithPublicHosts.
//
// The keyring is resolved per call, so a receiver picks up the far side's key
// rotation without a restart — and, more usefully, can carry both keys through
// a window of its own.
//
// Reads WithScheme, WithPublicHosts, WithClock, WithTolerance, and
// WithVerificationTime.
func NewVerifier(keys KeySource, opts ...Option) (*KeyringVerifier, error) {
	if keys == nil {
		return nil, ErrNilKeySource
	}

	cfg := newConfig(opts)

	if err := validateSchemes(cfg.schemes); err != nil {
		return nil, err
	}

	if cfg.publicHosts != nil {
		hosts, err := canonicalPublicHosts(cfg.publicHosts)
		if err != nil {
			return nil, err
		}

		cfg.publicHosts = hosts
	}

	return &KeyringVerifier{keys: keys, cfg: cfg}, nil
}

// Scheme returns the scheme this verifier accepts, or all of them separated by
// commas, in the order WithScheme gave them.
func (v *KeyringVerifier) Scheme() string { return strings.Join(v.cfg.schemes, ",") }

// VerifyRequest checks req's SignatureHeader against req.
//
// TimestampHeader is not consulted. It is a courtesy copy for a receiver that
// wants to shed a stale request before reading a body at all; the value this
// checks is the one inside the signed material, which is the only one an
// attacker cannot edit.
//
// Under v2 the path and query are taken from the request line as it arrived, so
// a middleware that rewrote req.URL on the way here does not matter. One that
// changed req.Method or req.Host does, and has to run after this.
func (v *KeyringVerifier) VerifyRequest(ctx context.Context, req *http.Request) error {
	if req == nil {
		return platformerrors.Wrap(platformerrors.ErrNilInputParameter, "nil request")
	}

	signature := req.Header.Get(SignatureHeader)
	if signature == "" {
		// The same error a wrong signature gets. An unsigned request and a
		// badly signed one are both "did not prove it holds the key", and
		// separating them tells a prober which header this endpoint reads.
		//
		// Checked before the body is read, so an unsigned request costs nothing
		// proportional to what it carried.
		return platformerrors.Wrapf(ErrInvalidSignature, "no %s header", SignatureHeader)
	}

	// Here as well as in the v2 material, so a verifier that also accepts v1
	// still refuses a host that is not its own.
	if v.cfg.publicHosts != nil {
		if _, err := matchPublicHost(req.Host, v.cfg.publicHosts); err != nil {
			return platformerrors.Wrap(ErrInvalidSignature, err.Error())
		}
	}

	body, err := RequestBody(req)
	if err != nil {
		return platformerrors.Wrap(err, "reading the request body to verify it")
	}

	keyring, err := v.keys.Keyring(ctx)
	if err != nil {
		return platformerrors.Wrap(err, "resolving the verification keyring")
	}

	return verify(keyring, signature, v.cfg.Freshness, v.cfg.schemes,
		func(scheme string, timestamp int64) ([]byte, error) {
			if scheme == SchemeV1 {
				return signingPayloadV1(timestamp, body), nil
			}

			target, targetErr := inboundTarget(req, v.cfg.publicHosts)
			if targetErr != nil {
				// A request whose target cannot be read cannot have been
				// signed, so this is a verdict about it and not a fault here.
				return nil, platformerrors.Wrap(ErrInvalidSignature, targetErr.Error())
			}

			return signingPayloadV2(timestamp, target, body), nil
		})
}
