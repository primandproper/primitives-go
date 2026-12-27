package inbound

import (
	"crypto/hmac"
	"crypto/sha256"
	"encoding/hex"
	"errors"
	"net/http"
	"slices"
	"strconv"
	"strings"
	"testing"
	"time"

	"github.com/shoenig/test"
	"github.com/shoenig/test/must"
	"pgregory.net/rapid"
)

// timestampedMAC signs "<timestamp>.<body>" with the standard library.
func timestampedMAC(secret, timestamp string, body []byte) []byte {
	mac := hmac.New(sha256.New, []byte(secret))
	mac.Write([]byte(timestamp + "."))
	mac.Write(body)

	return mac.Sum(nil)
}

func newPropertyTimestampedVerifier(t *testing.T) *TimestampedHMACVerifier {
	t.Helper()

	verifier, err := NewStripeVerifier(propertySecret, WithVerificationTime(signedAt))
	must.NoError(t, err)

	return verifier
}

func TestProperty_TimestampedHMACVerifier_RejectsUnsignedHeaders(T *testing.T) {
	T.Parallel()

	verifier := newPropertyTimestampedVerifier(T)
	now := strconv.FormatInt(signedAt.Unix(), 10)

	rapid.Check(T, func(t *rapid.T) {
		body := rapid.SliceOf(rapid.Byte()).Draw(t, "body")

		signature := rapid.Map(
			forgedMACs(
				timestampedMAC(propertySecret, now, body),
				timestampedMAC(foreignSecret, now, body),
				timestampedMAC("", now, body),
				// Signed under the right secret, at another time.
				timestampedMAC(propertySecret, "1", body),
			),
			func(mac []byte) string { return "v1=" + hex.EncodeToString(mac) },
		)
		element := rapid.OneOf(
			signature,
			rapid.SampledFrom([]string{"t=" + now, "t=", "v1=", "v1=zz", "v0=00", "=", "", " "}),
			rapid.Map(rapid.Int64(), func(n int64) string { return "t=" + strconv.FormatInt(n, 10) }),
			rapid.String(),
		)

		headers := headerBags(StripeSignatureHeader, rapid.OneOf(
			rapid.String(),
			rapid.Map(rapid.SliceOfN(element, 0, 6), func(elements []string) string { return strings.Join(elements, ",") }),
			// Well-formed and fresh, so that only the MACs are wrong.
			rapid.Map(rapid.SliceOfN(signature, 1, 4), func(elements []string) string {
				return "t=" + now + "," + strings.Join(elements, ",")
			}),
		)).Draw(t, "headers")

		err := verifier.Verify(T.Context(), headers, body)
		test.True(t, errors.Is(err, ErrInvalidSignature) || errors.Is(err, ErrStaleSignature), test.Sprintf("got %v", err))
	})
}

func TestProperty_TimestampedHMACVerifier_AcceptsOnlyWhatWasSigned(T *testing.T) {
	T.Parallel()

	verifier := newPropertyTimestampedVerifier(T)
	tolerance := int64(DefaultTolerance / time.Second)

	verify := func(header string, body []byte) error {
		headers := http.Header{}
		headers.Set(StripeSignatureHeader, header)

		return verifier.Verify(T.Context(), headers, body)
	}

	rapid.Check(T, func(t *rapid.T) {
		body := rapid.SliceOf(rapid.Byte()).Draw(t, "body")
		drift := rapid.Int64Range(-tolerance, tolerance).Draw(t, "drift")

		timestamp := strconv.FormatInt(signedAt.Unix()+drift, 10)
		header := "t=" + timestamp + ",v1=" + hex.EncodeToString(timestampedMAC(propertySecret, timestamp, body))

		must.NoError(t, verify(header, body))

		// A provider rolling its own secret sends a second v1, in either place.
		foreign := "v1=" + hex.EncodeToString(timestampedMAC(foreignSecret, timestamp, body))
		elements := slices.Insert(strings.Split(header, ","), rapid.IntRange(0, 2).Draw(t, "foreignAt"), foreign)
		test.NoError(t, verify(strings.Join(elements, ","), body))

		test.ErrorIs(t, verify(header, changedBody(t, body)), ErrInvalidSignature)

		changed := changedCharacter(t, header)
		err := verify(changed, body)

		// The case of a hex digit is not part of the MAC, and a "t" or "v1" has no
		// other spelling. Nothing else about the header may change.
		_, signature, _ := strings.Cut(header, ",v1=")
		if rest, ok := strings.CutSuffix(strings.ToLower(changed), signature); ok && changed[:len(rest)] == header[:len(rest)] {
			test.NoError(t, err)

			return
		}

		test.True(t, errors.Is(err, ErrInvalidSignature) || errors.Is(err, ErrStaleSignature), test.Sprintf("got %v", err))
	})
}
