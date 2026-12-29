package qrcodes

import (
	"bytes"
	"fmt"
	"net/url"
	"strings"
	"testing"

	"github.com/primandproper/primitives-go/v3/observability"

	"github.com/boombuler/barcode"
	"github.com/boombuler/barcode/qr"
	"github.com/shoenig/test"
	"github.com/shoenig/test/must"
)

// newRecordingBuilder builds a *StandardBuilder with a RecordingObserver swapped in, so a
// test can both drive BuildQRCode and assert that it observed an operation.
func newRecordingBuilder(t *testing.T) (*StandardBuilder, *observability.RecordingObserver) {
	t.Helper()

	b := NewBuilder("test-issuer")
	obs := observability.NewRecordingObserver()
	b.o11y = obs

	return b, obs
}

func TestNewBuilder(T *testing.T) {
	T.Parallel()

	T.Run("standard", func(t *testing.T) {
		t.Parallel()

		b := NewBuilder("test-issuer")
		test.NotNil(t, b)
	})
}

func Test_builder_BuildQRCode(T *testing.T) {
	T.Parallel()

	T.Run("standard", func(t *testing.T) {
		t.Parallel()
		ctx := t.Context()

		b, obs := newRecordingBuilder(t)

		actual, err := b.BuildQRCode(ctx, "username", "two-factor-secret")
		must.NoError(t, err)
		test.NotEq(t, "", actual)
		// The image is PNG-encoded, so the data URI must advertise image/png.
		test.StrHasPrefix(t, "data:image/png;base64,", actual)

		// BuildQRCode attaches no values, but it must still open and end an operation.
		obs.ObservedOperationWithData(t, map[string]any{})
	})

	T.Run("with content exceeding QR capacity", func(t *testing.T) {
		t.Parallel()
		ctx := t.Context()

		b := NewBuilder("test-issuer")

		// A username longer than the maximum QR code capacity forces qr.Encode to fail.
		actual, err := b.BuildQRCode(ctx, strings.Repeat("a", 4000), "two-factor-secret")
		test.EqOp(t, "", actual)
		test.Error(t, err)
	})

	T.Run("with scale error", func(t *testing.T) {
		t.Parallel()
		ctx := t.Context()

		b := NewBuilder("test-issuer")
		b.scale = func(barcode.Barcode, int, int) (barcode.Barcode, error) {
			return nil, fmt.Errorf("scale error")
		}

		actual, err := b.BuildQRCode(ctx, "username", "two-factor-secret")
		test.EqOp(t, "", actual)
		test.Error(t, err)
	})

	T.Run("with png encode error", func(t *testing.T) {
		t.Parallel()
		ctx := t.Context()

		b := NewBuilder("test-issuer")
		b.pngEncode = func(*bytes.Buffer, barcode.Barcode) error {
			return fmt.Errorf("png encode error")
		}

		actual, err := b.BuildQRCode(ctx, "username", "two-factor-secret")
		test.EqOp(t, "", actual)
		test.Error(t, err)
	})

	T.Run("escapes issuer, username, and secret containing reserved characters", func(t *testing.T) {
		t.Parallel()
		ctx := t.Context()

		b := NewBuilder("My & App")

		var captured string
		b.qrEncode = func(content string, _ qr.ErrorCorrectionLevel, _ qr.Encoding) (barcode.Barcode, error) {
			captured = content
			return nil, fmt.Errorf("stop after capturing the otpauth URI")
		}

		_, err := b.BuildQRCode(ctx, "user name", "SECRET&123")
		test.Error(t, err)

		parsed, err := url.Parse(captured)
		must.NoError(t, err)
		test.EqOp(t, "otpauth", parsed.Scheme)
		test.EqOp(t, "totp", parsed.Host)
		test.EqOp(t, "My & App", parsed.Query().Get("issuer"))
		test.EqOp(t, "SECRET&123", parsed.Query().Get("secret"))
		// The label decodes back to the literal "issuer:username".
		test.StrContains(t, parsed.Path, "My & App:user name")
	})
}

func TestStandardBuilder_OTPAuthURI(T *testing.T) {
	T.Parallel()

	T.Run("encodes spaces as %20", func(t *testing.T) {
		t.Parallel()

		actual := NewBuilder("Acme Cloud").OTPAuthURI("user name", "SECRET")

		test.EqOp(t, "otpauth://totp/Acme%20Cloud:user%20name?issuer=Acme%20Cloud&secret=SECRET", actual)
	})

	T.Run("keeps a literal plus in the issuer", func(t *testing.T) {
		t.Parallel()

		parsed, err := url.Parse(NewBuilder("Acme + Co").OTPAuthURI("username", "SECRET"))
		must.NoError(t, err)

		test.StrContains(t, parsed.RawQuery, "issuer=Acme%20%2B%20Co")
		test.EqOp(t, "Acme + Co", parsed.Query().Get("issuer"))
	})

	T.Run("is what the QR code encodes", func(t *testing.T) {
		t.Parallel()

		b := NewBuilder("Acme Cloud")

		var captured string
		b.qrEncode = func(content string, level qr.ErrorCorrectionLevel, mode qr.Encoding) (barcode.Barcode, error) {
			captured = content
			return qr.Encode(content, level, mode)
		}

		_, err := b.BuildQRCode(t.Context(), "username", "SECRET")
		must.NoError(t, err)
		test.EqOp(t, b.OTPAuthURI("username", "SECRET"), captured)
	})
}
