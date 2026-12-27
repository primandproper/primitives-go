package requestsigning

import (
	"bytes"
	"encoding/hex"
	"errors"
	"net/http"
	"slices"
	"strconv"
	"strings"
	"testing"

	"github.com/shoenig/test"
	"github.com/shoenig/test/must"
	"pgregory.net/rapid"
)

var (
	propertyKeys    = Keyring{Current: []byte("current"), Previous: []byte("previous")}
	propertyForeign = Keyring{Current: []byte("foreign"), Previous: []byte("foreigner")}
)

// arbitrarySignatures generates any header at all, and headers built from the
// parts of a real one in the wrong number, order or form. None of them holds a
// MAC of anything.
func arbitrarySignatures() *rapid.Generator[string] {
	mac := rapid.Map(rapid.SliceOfN(rapid.Byte(), 0, 40), func(b []byte) string { return "s=" + hex.EncodeToString(b) })
	component := rapid.OneOf(
		rapid.SampledFrom([]string{"t=" + strconv.FormatInt(signingTime.Unix(), 10), "t=", "s=", "s", "=", "", "s=zz", "s=abc", "t=1e9", "x=1", "t=9223372036854775807", "t=-9223372036854775808"}),
		rapid.Map(rapid.Int64(), func(n int64) string { return "t=" + strconv.FormatInt(n, 10) }),
		mac,
		rapid.String(),
	)

	return rapid.OneOf(
		rapid.String(),
		// Well-formed but for the MACs, for having too many of them, and
		// sometimes for one that is not whole.
		rapid.Custom(func(t *rapid.T) string {
			macs := rapid.IntRange(0, maxSignatureComponents+2).Draw(t, "macs")

			return SchemeV1 + ",t=" + strconv.FormatInt(signingTime.Unix(), 10) + "," + strings.Join(rapid.SliceOfN(mac, macs, macs).Draw(t, "s"), ",") +
				rapid.SampledFrom([]string{"", "", ",s=abc", ",s=abzz"}).Draw(t, "malformed")
		}),
		rapid.Custom(func(t *rapid.T) string {
			scheme := rapid.SampledFrom([]string{SchemeV1, SchemeV2, " v1 ", "v3", ""}).Draw(t, "scheme")

			return strings.Join(append([]string{scheme}, rapid.SliceOfN(component, 0, maxSignatureComponents+2).Draw(t, "components")...), ",")
		}),
	)
}

func TestProperty_ParseSignature_ArbitraryHeader(T *testing.T) {
	T.Parallel()

	accepted := []string{SchemeV2, SchemeV1}

	rapid.Check(T, func(t *rapid.T) {
		signature := arbitrarySignatures().Draw(t, "signature")

		scheme, _, candidates, err := parseSignature(signature, accepted)
		if err != nil {
			test.ErrorIs(t, err, ErrInvalidSignature)
			test.SliceEmpty(t, candidates)

			return
		}

		test.SliceContains(t, accepted, scheme)
		test.Between(t, 1, len(candidates), maxSignatureComponents)

		// Each candidate is the whole of one component, not what could be read
		// of a malformed one.
		var components []string
		for component := range strings.SplitSeq(signature, ",") {
			components = append(components, strings.TrimSpace(component))
		}

		test.Less(t, maxSignatureComponents+1, len(components))

		for _, candidate := range candidates {
			test.True(t, slices.ContainsFunc(components, func(component string) bool {
				return strings.EqualFold(component, "s="+hex.EncodeToString(candidate))
			}))
		}
	})
}

// TestProperty_Verify_RejectsArbitraryHeader covers headers that are mostly
// malformed. TestProperty_Verify_RejectsForgedHeader covers the ones that parse.
func TestProperty_Verify_RejectsArbitraryHeader(T *testing.T) {
	T.Parallel()

	verifier, err := NewVerifier(StaticKeyring(propertyKeys), WithScheme(SchemeV2, SchemeV1), WithVerificationTime(signingTime))
	must.NoError(T, err)

	rapid.Check(T, func(t *rapid.T) {
		signature := arbitrarySignatures().Draw(t, "signature")
		body := rapid.SliceOf(rapid.Byte()).Draw(t, "body")

		req, reqErr := http.NewRequestWithContext(T.Context(), http.MethodPost, "http://api.example.com/x?a=1", bytes.NewReader(body))
		must.NoError(t, reqErr)
		req.Header.Set(SignatureHeader, signature)

		for _, got := range []error{
			verifier.VerifyRequest(T.Context(), req),
			Verify(propertyKeys, body, signature, WithVerificationTime(signingTime)),
		} {
			test.True(t, errors.Is(got, ErrInvalidSignature) || errors.Is(got, ErrStaleSignature), test.Sprintf("got %v", got))
		}
	})
}

// TestProperty_Verify_RejectsForgedHeader presents well-formed, fresh headers
// whose MACs were not made with a key in the ring over this request, so that the
// MAC comparison is all that stands between them and acceptance. Each MAC is
// a real one from another key, scheme or body, or this request's own with a bit
// changed or bytes missing.
func TestProperty_Verify_RejectsForgedHeader(T *testing.T) {
	T.Parallel()

	both, err := NewVerifier(StaticKeyring(propertyKeys), WithScheme(SchemeV2, SchemeV1), WithVerificationTime(signingTime))
	must.NoError(T, err)

	rapid.Check(T, func(t *rapid.T) {
		body := rapid.SliceOf(rapid.Byte()).Draw(t, "body")

		newRequest := func(payload []byte) *http.Request {
			req, reqErr := http.NewRequestWithContext(T.Context(), http.MethodPost, "http://api.example.com/x?a=1", bytes.NewReader(payload))
			must.NoError(t, reqErr)

			return req
		}

		macs := func(keys Keyring, scheme string, payload []byte) [][]byte {
			signer, signerErr := NewSigner(StaticKeyring(keys), WithScheme(scheme), WithClock(fixedClock(signingTime)))
			must.NoError(t, signerErr)

			req := newRequest(payload)
			must.NoError(t, signer.SignRequest(T.Context(), req))

			_, _, parsed, parseErr := parseSignature(req.Header.Get(SignatureHeader), []string{scheme})
			must.NoError(t, parseErr)
			must.SliceLen(t, 2, parsed)

			return parsed
		}

		scheme, other := SchemeV1, SchemeV2
		if rapid.Bool().Draw(t, "v2") {
			scheme, other = other, scheme
		}

		genuine := macs(propertyKeys, scheme, body)

		whole := slices.Concat(
			macs(propertyForeign, scheme, body),
			macs(propertyKeys, other, body),
			macs(propertyKeys, scheme, append([]byte("x"), body...)),
		)

		forged := rapid.SliceOfN(rapid.Custom(func(t *rapid.T) []byte {
			mac := slices.Clone(rapid.SampledFrom(genuine).Draw(t, "genuine"))

			switch rapid.SampledFrom([]string{"whole", "truncated", "extended", "flipped"}).Draw(t, "forgery") {
			case "truncated":
				return mac[:rapid.IntRange(0, len(mac)-1).Draw(t, "length")]
			case "extended":
				return append(mac, rapid.Byte().Draw(t, "extra"))
			case "flipped":
				mac[rapid.IntRange(0, len(mac)-1).Draw(t, "index")] ^= rapid.ByteRange(1, 255).Draw(t, "bits")

				return mac
			default:
				return rapid.SampledFrom(whole).Draw(t, "other")
			}
		}), 1, maxSignatureComponents-2).Draw(t, "forged")

		render := func(candidates [][]byte) string {
			signature := scheme + ",t=" + strconv.FormatInt(signingTime.Unix(), 10)
			for _, mac := range candidates {
				signature += ",s=" + hex.EncodeToString(mac)
			}

			return signature
		}

		verify := func(signature string) error {
			req := newRequest(body)
			req.Header.Set(SignatureHeader, signature)

			return both.VerifyRequest(T.Context(), req)
		}

		// The same rendering of the real MACs verifies, so a refusal below is
		// about the MACs.
		must.NoError(t, verify(render(genuine)))

		test.ErrorIs(t, verify(render(forged)), ErrInvalidSignature)

		if scheme == SchemeV1 {
			test.ErrorIs(t, Verify(propertyKeys, body, render(forged), WithVerificationTime(signingTime)), ErrInvalidSignature)
		}
	})
}
