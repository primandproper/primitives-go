package cookies

import (
	"context"
	"encoding/base64"
	"encoding/binary"
	"encoding/json"
	"fmt"
	"net/http"
	"strings"
	"time"

	"github.com/primandproper/primitives-go/v3/clock"
	"github.com/primandproper/primitives-go/v3/cryptography/encryption"
	"github.com/primandproper/primitives-go/v3/errors"
	"github.com/primandproper/primitives-go/v3/observability"
	"github.com/primandproper/primitives-go/v3/observability/keys"
)

const (
	// maxEncodedLength is the longest encoded value Encode hands back.
	maxEncodedLength = 4096

	// issuedAtLength is the size of the issue time at the front of the plaintext:
	// big-endian unix seconds.
	issuedAtLength = 8

	// associatedDataPrefix separates cookies from anything else encrypted under
	// the same ring.
	associatedDataPrefix = "cookie:"
)

// valueEncoding is strict so that each cookie has exactly one spelling: without
// it, the unused low bits of the final character could be changed and the value
// would still decode.
var valueEncoding = base64.RawURLEncoding.Strict()

// Encryptor is the key ring cookies are encrypted with. It is a type of its own
// so that a container can hold it beside the encryption.EncryptorDecryptor that
// everything else uses.
type Encryptor interface {
	encryption.EncryptorDecryptor
}

type Manager interface {
	Encode(ctx context.Context, name string, value any) (string, error)
	Decode(ctx context.Context, name, value string, dst any) error
	BuildCookie(ctx context.Context, name string, value any) (*http.Cookie, error)
}

var _ Manager = (*CookieManager)(nil)

// CookieManager is the Manager backed by an encryption.EncryptorDecryptor. It is
// exported, and returned by NewManager, so a caller can depend on the manager it
// built rather than on the Manager seam.
type CookieManager struct {
	o11y       observability.Observer
	enc        encryption.EncryptorDecryptor
	clock      clock.Clock
	domain     string
	lifetime   time.Duration
	sameSite   http.SameSite
	secureOnly bool
}

// sameSiteMode maps a Config.SameSite string to its http.SameSite mode,
// defaulting to Lax for the empty (or any unexpected) value. Validation in
// Config rejects unsupported values before they reach here.
func sameSiteMode(s string) http.SameSite {
	switch strings.ToLower(s) {
	case SameSiteStrict:
		return http.SameSiteStrictMode
	case SameSiteNone:
		return http.SameSiteNoneMode
	default:
		return http.SameSiteLaxMode
	}
}

// NewManager returns a CookieManager that encrypts cookies with enc, which is
// ordinarily an *encryption.Keyring.
func NewManager(cfg *Config, enc encryption.EncryptorDecryptor, opts ...Option) (*CookieManager, error) {
	if cfg == nil {
		return nil, errors.Wrap(errors.ErrNilInputParameter, "cookie config")
	}

	if enc == nil {
		return nil, errors.Wrap(errors.ErrNilInputParameter, "cookie encryptor")
	}

	if err := cfg.ValidateWithContext(context.Background()); err != nil {
		return nil, fmt.Errorf("validating cookie config: %w", err)
	}

	o := newOptions(opts)

	return &CookieManager{
		o11y:       observability.NewObserver("cookie_manager", o.logger, o.tracerProvider),
		enc:        enc,
		clock:      o.clock,
		domain:     cfg.Domain,
		lifetime:   cfg.Lifetime.Duration(),
		sameSite:   sameSiteMode(cfg.SameSite),
		secureOnly: cfg.SecureOnly,
	}, nil
}

// associatedData binds a ciphertext to the cookie name it was issued under.
func associatedData(name string) []byte {
	return []byte(associatedDataPrefix + name)
}

// seal renders the encoded value of a cookie issued at issuedAt.
func (m *CookieManager) seal(ctx context.Context, name string, value any, issuedAt time.Time) (string, error) {
	payload, err := json.Marshal(value)
	if err != nil {
		return "", errors.Wrap(err, "marshaling cookie value")
	}

	plaintext := make([]byte, 0, issuedAtLength+len(payload))
	plaintext = binary.BigEndian.AppendUint64(plaintext, uint64(issuedAt.Unix()))
	plaintext = append(plaintext, payload...)

	ciphertext, err := m.enc.Encrypt(ctx, plaintext, associatedData(name))
	if err != nil {
		return "", errors.Wrap(err, "encrypting cookie")
	}

	if length := valueEncoding.EncodedLen(len(ciphertext)); length > maxEncodedLength {
		return "", errors.Wrapf(ErrValueTooLong, "%d bytes exceeds %d", length, maxEncodedLength)
	}

	return valueEncoding.EncodeToString(ciphertext), nil
}

// Encode marshals value to JSON and encrypts it, along with the current time,
// into a cookie value that only decodes under the same name. A value that would
// be too long for a browser to keep is ErrValueTooLong.
func (m *CookieManager) Encode(ctx context.Context, name string, value any) (string, error) {
	ctx, op := m.o11y.Begin(ctx, observability.WithValue(keys.NameKey, name))
	defer op.End()

	encoded, err := m.seal(ctx, name, value, m.clock.Now())
	if err != nil {
		return "", op.Error(err, "encoding cookie")
	}

	return encoded, nil
}

// BuildCookie encodes value and returns a ready-to-set *http.Cookie carrying
// the manager's configured security attributes: Secure from SecureOnly, Domain,
// SameSite, and MaxAge/Expires from Lifetime, plus a non-negotiable HttpOnly
// default. Callers hand the result to http.SetCookie.
func (m *CookieManager) BuildCookie(ctx context.Context, name string, value any) (*http.Cookie, error) {
	ctx, op := m.o11y.Begin(ctx, observability.WithValue(keys.NameKey, name))
	defer op.End()

	issuedAt := m.clock.Now()

	encoded, err := m.seal(ctx, name, value, issuedAt)
	if err != nil {
		return nil, op.Error(err, "encoding cookie")
	}

	return &http.Cookie{
		Name:     name,
		Value:    encoded,
		Path:     "/",
		Domain:   m.domain,
		HttpOnly: true,
		Secure:   m.secureOnly,
		SameSite: m.sameSite,
		MaxAge:   int(m.lifetime.Seconds()),
		Expires:  issuedAt.Add(m.lifetime),
	}, nil
}

// Decode decrypts a value Encode or BuildCookie produced under the same name and
// unmarshals it into dst, a pointer. dst is written only once the cookie is known
// to be authentic and within its lifetime.
//
// A value that is not authentic is encryption.ErrAuthenticationFailed whatever
// the reason, one that is not a cookie at all is ErrMalformed, and an authentic
// one older than Config.Lifetime is ErrExpired.
func (m *CookieManager) Decode(ctx context.Context, name, value string, dst any) error {
	ctx, op := m.o11y.Begin(ctx, observability.WithValue(keys.NameKey, name))
	defer op.End()

	ciphertext, err := valueEncoding.DecodeString(value)
	if err != nil {
		return op.Error(errors.Wrap(ErrMalformed, "value is not base64url"), "decoding cookie")
	}

	// No ciphertext is shorter than its plaintext, so this needs no key to say.
	if len(ciphertext) < issuedAtLength {
		return op.Error(errors.Wrap(ErrMalformed, "value is too short"), "decoding cookie")
	}

	plaintext, err := m.enc.Decrypt(ctx, ciphertext, associatedData(name))
	if err != nil {
		if !isRejection(err) {
			return op.Error(err, "decrypting cookie")
		}

		// The log and span keep the cause, since a retired key is worth an
		// operator's attention. The caller, who may repeat what it is told to
		// whoever sent the cookie, gets one answer for all of them.
		op.Acknowledge(err, "decrypting cookie")

		return errors.Wrap(encryption.ErrAuthenticationFailed, "decoding cookie")
	}

	if len(plaintext) < issuedAtLength {
		return op.Error(errors.Wrap(ErrMalformed, "value holds no issue time"), "decoding cookie")
	}

	issuedAt := time.Unix(int64(binary.BigEndian.Uint64(plaintext)), 0)
	if m.clock.Now().Sub(issuedAt) > m.lifetime {
		return op.Error(ErrExpired, "decoding cookie")
	}

	if err = json.Unmarshal(plaintext[issuedAtLength:], dst); err != nil {
		return op.Error(err, "unmarshaling cookie value")
	}

	return nil
}

// isRejection reports whether a Decrypt error is a verdict on the ciphertext,
// as opposed to a failure to reach one, such as a canceled context.
//
// The frame's own errors are included: its version, key ID length and key ID are
// all bytes a client can edit, so reporting them apart from a failed tag would
// say which byte was changed, or which keys the ring holds.
func isRejection(err error) bool {
	return errors.Is(err, encryption.ErrAuthenticationFailed) ||
		errors.Is(err, encryption.ErrUnknownKeyID) ||
		errors.Is(err, encryption.ErrMalformedCiphertext) ||
		errors.Is(err, encryption.ErrUnsupportedCiphertextVersion)
}
