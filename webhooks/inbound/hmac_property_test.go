package inbound

import (
	"bytes"
	"crypto/hmac"
	"crypto/sha256"
	"crypto/sha512"
	"encoding/base64"
	"encoding/hex"
	"hash"
	"net/http"
	"slices"
	"strings"
	"testing"

	"github.com/shoenig/test"
	"github.com/shoenig/test/must"
	"pgregory.net/rapid"
)

// The secret every property's verifier holds, and one that none does.
const (
	propertySecret = "held"
	foreignSecret  = "not held"
)

// headerBags generates a delivery's headers, nil included, in which name is often
// present and holds one or more of values.
func headerBags(name string, values *rapid.Generator[string]) *rapid.Generator[http.Header] {
	return rapid.Custom(func(t *rapid.T) http.Header {
		headers := http.Header(rapid.MapOfN(rapid.String(), rapid.SliceOfN(rapid.String(), 0, 2), 0, 2).Draw(t, "others"))

		switch rapid.IntRange(0, 9).Draw(t, "presence") {
		case 0:
			return nil
		case 1:
			return headers
		default:
			headers[http.CanonicalHeaderKey(name)] = rapid.SliceOfN(values, 0, 2).Draw(t, name)

			return headers
		}
	})
}

// changedBody draws a body that differs from body by one byte, added or altered.
func changedBody(t *rapid.T, body []byte) []byte {
	at := rapid.IntRange(0, len(body)).Draw(t, "changedAt")

	if at == len(body) || rapid.Bool().Draw(t, "insert") {
		return slices.Insert(slices.Clone(body), at, rapid.Byte().Draw(t, "inserted"))
	}

	changed := slices.Clone(body)
	changed[at] ^= rapid.ByteRange(1, 255).Draw(t, "bits")

	return changed
}

// changedCharacter draws a header value that differs from value by one printable
// character, which is as much as a header can hold. The last few are drawn often.
func changedCharacter(t *rapid.T, value string) string {
	at := len(value) - rapid.OneOf(rapid.IntRange(1, 4), rapid.IntRange(1, len(value))).Draw(t, "fromEnd")
	replacement := rapid.ByteRange(0x20, 0x7e).Filter(func(b byte) bool { return b != value[at] }).Draw(t, "replacement")

	return value[:at] + string(rune(replacement)) + value[at+1:]
}

// forgedMACs generates MACs that are not mac: bytes with nothing to do with it,
// the ones given in others, and mac itself with bytes missing, up to all of them.
func forgedMACs(mac []byte, others ...[]byte) *rapid.Generator[[]byte] {
	return rapid.OneOf(
		rapid.Just([]byte{}),
		rapid.SliceOfN(rapid.Byte(), 0, len(mac)+1).Filter(func(b []byte) bool { return !bytes.Equal(b, mac) }),
		rapid.SampledFrom(others),
		rapid.Map(rapid.IntRange(0, len(mac)-1), func(n int) []byte { return mac[:n] }),
	)
}

// hmacCase is one HMACScheme together with how a provider on it signs, spelled
// from the standard library rather than through the code under test.
type hmacCase struct {
	newHash func() hash.Hash
	encode  func([]byte) string
	decode  func(string) ([]byte, error)
	scheme  HMACScheme
}

func (c *hmacCase) mac(secret string, body []byte) []byte {
	mac := hmac.New(c.newHash, []byte(secret))
	mac.Write(body)

	return mac.Sum(nil)
}

func (c *hmacCase) header(mac []byte) string { return c.scheme.Prefix + c.encode(mac) }

func hmacCases() *rapid.Generator[*hmacCase] {
	return rapid.Custom(func(t *rapid.T) *hmacCase {
		c := &hmacCase{
			newHash: sha256.New,
			encode:  hex.EncodeToString,
			decode:  hex.DecodeString,
			scheme: HMACScheme{
				Provider: "acme",
				Header:   "X-Acme-Signature",
				Prefix:   rapid.SampledFrom([]string{"", "sha256=", "v0:"}).Draw(t, "prefix"),
			},
		}

		if rapid.Bool().Draw(t, "sha512") {
			c.scheme.Digest, c.newHash = DigestSHA512, sha512.New
		}

		if rapid.Bool().Draw(t, "base64") {
			c.scheme.Encoding, c.encode, c.decode = EncodingBase64, base64.StdEncoding.EncodeToString, base64.StdEncoding.DecodeString
		}

		return c
	})
}

func (c *hmacCase) verifier(t *rapid.T) *HMACVerifier {
	verifier, err := NewHMACVerifier(&c.scheme, propertySecret)
	must.NoError(t, err)

	return verifier
}

func TestProperty_HMACVerifier_RejectsUnsignedHeaders(T *testing.T) {
	T.Parallel()

	rapid.Check(T, func(t *rapid.T) {
		c := hmacCases().Draw(t, "scheme")
		body := rapid.SliceOf(rapid.Byte()).Draw(t, "body")

		headers := headerBags(c.scheme.Header, rapid.OneOf(
			rapid.String(),
			rapid.Map(rapid.String(), func(s string) string { return c.scheme.Prefix + s }),
			rapid.Map(forgedMACs(c.mac(propertySecret, body), c.mac(foreignSecret, body), c.mac("", body)), c.header),
		)).Draw(t, "headers")

		test.ErrorIs(t, c.verifier(t).Verify(T.Context(), headers, body), ErrInvalidSignature)
	})
}

func TestProperty_HMACVerifier_AcceptsOnlyWhatWasSigned(T *testing.T) {
	T.Parallel()

	rapid.Check(T, func(t *rapid.T) {
		c := hmacCases().Draw(t, "scheme")
		body := rapid.SliceOf(rapid.Byte()).Draw(t, "body")
		verifier := c.verifier(t)

		mac := c.mac(propertySecret, body)
		header := c.header(mac)

		must.NoError(t, verifier.Verify(T.Context(), signedHeaders(c.scheme.Header, header), body))

		test.ErrorIs(t,
			verifier.Verify(T.Context(), signedHeaders(c.scheme.Header, header), changedBody(t, body)),
			ErrInvalidSignature)

		// The signature is the MAC and not its spelling. Hex reads the same in
		// either case, as EncodingHex documents, and base64 has bits at the end
		// that decode to nothing, so those changes leave the signature as it was.
		changed := changedCharacter(t, header)
		err := verifier.Verify(T.Context(), signedHeaders(c.scheme.Header, changed), body)

		if encoded, ok := strings.CutPrefix(changed, c.scheme.Prefix); ok {
			if decoded, decodeErr := c.decode(encoded); decodeErr == nil && bytes.Equal(decoded, mac) {
				test.NoError(t, err)

				return
			}
		}

		test.ErrorIs(t, err, ErrInvalidSignature)
	})
}
