package qrcodes

import (
	"bytes"
	"context"
	"encoding/base64"
	"fmt"
	"image/png"
	"net/url"
	"strings"

	"github.com/primandproper/primitives-go/v3/observability"
	"github.com/primandproper/primitives-go/v3/observability/keys"

	"github.com/boombuler/barcode"
	"github.com/boombuler/barcode/qr"
)

const (
	o11yName          = "qr_code_builder"
	base64ImagePrefix = "data:image/png;base64,"
)

type (
	// Builder generates QR codes for TOTP two-factor authentication.
	Builder interface {
		// BuildQRCode returns a PNG data URI of the QR code that encodes what
		// OTPAuthURI returns for the same arguments.
		BuildQRCode(ctx context.Context, username, twoFactorSecret string) (string, error)
		// OTPAuthURI returns the otpauth:// URI, for a caller offering manual entry
		// beside the QR code. It contains the secret, so keep it out of logs.
		OTPAuthURI(username, twoFactorSecret string) string
	}

	// Issuer identifies the service that issued the TOTP secret.
	Issuer string

	// StandardBuilder is the one Builder implementation. It is exported, and
	// returned by NewBuilder, so a caller can depend on the builder it built
	// rather than on the Builder seam.
	StandardBuilder struct {
		o11y       observability.Observer
		qrEncode   func(content string, level qr.ErrorCorrectionLevel, mode qr.Encoding) (barcode.Barcode, error)
		scale      func(bc barcode.Barcode, width, height int) (barcode.Barcode, error)
		pngEncode  func(b *bytes.Buffer, img barcode.Barcode) error
		totpIssuer Issuer
	}
)

var _ Builder = (*StandardBuilder)(nil)

// NewBuilder returns a new QR code Builder.
func NewBuilder(issuer Issuer, opts ...Option) *StandardBuilder {
	o := newOptions(opts)

	return &StandardBuilder{
		o11y:       observability.NewObserver(o11yName, o.logger, o.tracerProvider),
		totpIssuer: issuer,
		qrEncode:   qr.Encode,
		scale:      barcode.Scale,
		pngEncode: func(b *bytes.Buffer, img barcode.Barcode) error {
			return png.Encode(b, img)
		},
	}
}

// OTPAuthURI returns the otpauth:// URI that BuildQRCode encodes for the same
// username and secret. It contains the secret, so keep it out of logs.
func (s *StandardBuilder) OTPAuthURI(username, twoFactorSecret string) string {
	// otpauth://totp/{{ .Issuer }}:{{ .Username }}?secret={{ .Secret }}&issuer={{ .Issuer }}
	// The issuer, username, and secret are escaped so values containing spaces or reserved
	// characters (&, #, ?, ...) produce a valid, correctly-parsed URI.
	query := url.Values{}
	query.Set("secret", twoFactorSecret)
	query.Set("issuer", string(s.totpIssuer))

	// Encode writes a space as "+", which some authenticator apps display literally.
	// It writes a literal plus as "%2B", so every "+" in its output is a space.
	return fmt.Sprintf(
		"otpauth://totp/%s?%s",
		url.PathEscape(fmt.Sprintf("%s:%s", s.totpIssuer, username)),
		strings.ReplaceAll(query.Encode(), "+", "%20"),
	)
}

// BuildQRCode builds a QR code for a given username and secret.
func (s *StandardBuilder) BuildQRCode(ctx context.Context, username, twoFactorSecret string) (string, error) {
	_, op := s.o11y.Begin(ctx)
	defer op.End()

	otpString := s.OTPAuthURI(username, twoFactorSecret)

	op.Set(keys.UsernameKey, username).Set(keys.LengthKey, len(otpString))

	// encode two factor secret as authenticator-friendly QR code
	qrCode, err := s.qrEncode(otpString, qr.L, qr.Auto)
	if err != nil {
		return "", observability.PrepareError(err, op.Span(), "encoding OTP string")
	}

	// scale the QR code so that it's not a PNG for ants.
	qrCode, err = s.scale(qrCode, 256, 256)
	if err != nil {
		return "", observability.PrepareError(err, op.Span(), "scaling QR code")
	}

	// encode the QR code to PNG.
	var b bytes.Buffer
	if err = s.pngEncode(&b, qrCode); err != nil {
		return "", observability.PrepareError(err, op.Span(), "encoding QR code to PNG")
	}

	// base64 encode the image for easy HTML use.
	return fmt.Sprintf("%s%s", base64ImagePrefix, base64.StdEncoding.EncodeToString(b.Bytes())), nil
}
