package inbound

import (
	"bytes"
	"encoding/base64"
	"net/url"
	"slices"
	"strings"
	"testing"

	"github.com/shoenig/test"
	"github.com/shoenig/test/must"
	"pgregory.net/rapid"
)

// formPair is one parameter of a form, before encoding.
type formPair struct {
	key, value string
}

// encodeForm encodes pairs in the order given, which url.Values.Encode would not.
func encodeForm(pairs []formPair) []byte {
	encoded := make([]string, 0, len(pairs))
	for i := range pairs {
		encoded = append(encoded, url.QueryEscape(pairs[i].key)+"="+url.QueryEscape(pairs[i].value))
	}

	return []byte(strings.Join(encoded, "&"))
}

// formPairs generates a form's parameters, with some keys repeated.
func formPairs() *rapid.Generator[[]formPair] {
	return rapid.SliceOfN(rapid.Custom(func(t *rapid.T) formPair {
		return formPair{
			key:   rapid.OneOf(rapid.SampledFrom([]string{"To", "From", TwilioMessageSidParam}), rapid.String()).Draw(t, "key"),
			value: rapid.String().Draw(t, "value"),
		}
	}), 0, 5)
}

// twilioURLs draws a webhook URL as it is configured, and as Twilio signs it,
// which may differ in whether the scheme's default port is spelled out.
func twilioURLs(t *rapid.T) (configured, signed string) {
	origin := rapid.SampledFrom([][]string{
		{"https://example.com", "https://example.com:443"},
		{"http://example.com", "http://example.com:80"},
		{"https://example.com:8443"},
	}).Draw(t, "origin")
	rest := rapid.StringMatching(`(/[a-z%.]{0,5}){0,2}(\?[a-z=&]{1,8})?`).Draw(t, "rest")
	rest = strings.ReplaceAll(rest, "%", "%2F")

	return rapid.SampledFrom(origin).Draw(t, "configured") + rest, rapid.SampledFrom(origin).Draw(t, "signed") + rest
}

// signForm signs pairs as Twilio does, through the helper that does not use the
// code under test.
func signForm(t *testing.T, secret, signedURL string, pairs []formPair) string {
	t.Helper()

	params := url.Values{}
	for i := range pairs {
		params.Add(pairs[i].key, pairs[i].value)
	}

	for key := range params {
		slices.Sort(params[key])
	}

	return signTwilio(t, secret, signedURL, params)
}

func TestProperty_TwilioVerifier_RejectsUnsignedHeaders(T *testing.T) {
	T.Parallel()

	decode := func(t *rapid.T, signature string) []byte {
		mac, err := base64.StdEncoding.DecodeString(signature)
		must.NoError(t, err)

		return mac
	}

	rapid.Check(T, func(t *rapid.T) {
		configured, signedURL := twilioURLs(t)
		pairs := formPairs().Draw(t, "form")

		verifier, err := NewTwilioVerifier(propertySecret, configured)
		must.NoError(t, err)

		headers := headerBags(TwilioSignatureHeader, rapid.OneOf(
			rapid.String(),
			rapid.Map(
				forgedMACs(
					decode(t, signForm(T, propertySecret, signedURL, pairs)),
					decode(t, signForm(T, foreignSecret, signedURL, pairs)),
					decode(t, signForm(T, "", signedURL, pairs)),
					// Signed under the right secret, for another endpoint.
					decode(t, signForm(T, propertySecret, "https://other.example/", pairs)),
				),
				base64.StdEncoding.EncodeToString,
			),
		)).Draw(t, "headers")

		body := rapid.OneOf(
			rapid.Just(encodeForm(pairs)),
			rapid.SliceOf(rapid.Byte()),
		).Draw(t, "body")

		test.ErrorIs(t, verifier.Verify(T.Context(), headers, body), ErrInvalidSignature)
	})
}

func TestProperty_TwilioVerifier_AcceptsOnlyWhatWasSigned(T *testing.T) {
	T.Parallel()

	rapid.Check(T, func(t *rapid.T) {
		configured, signedURL := twilioURLs(t)
		pairs := formPairs().Draw(t, "form")

		verifier, err := NewTwilioVerifier(propertySecret, configured)
		must.NoError(t, err)

		signature := signForm(T, propertySecret, signedURL, pairs)
		headers := signedHeaders(TwilioSignatureHeader, signature)

		// The order parameters arrive in is not signed.
		body := encodeForm(rapid.Permutation(pairs).Draw(t, "wireOrder"))
		must.NoError(t, verifier.Verify(T.Context(), headers, body))

		// Every change here adds a letter to what is signed. A change that only
		// moves characters between a key and its value is left out: Twilio signs
		// them with nothing in between, so "a=bc" and "ab=c" have one signature.
		letters := rapid.StringMatching(`[a-z]{1,4}`).Draw(t, "letters")
		changed := slices.Clone(pairs)

		if at := rapid.IntRange(0, len(pairs)).Draw(t, "changedAt"); at == len(pairs) {
			changed = append(changed, formPair{key: letters, value: rapid.String().Draw(t, "added")})
		} else if rapid.Bool().Draw(t, "changeKey") {
			changed[at].key += letters
		} else {
			changed[at].value += letters
		}

		test.ErrorIs(t, verifier.Verify(T.Context(), headers, encodeForm(changed)), ErrInvalidSignature)

		// Not form-encoded at all.
		test.ErrorIs(t, verifier.Verify(T.Context(), headers, append(slices.Clone(body), "%"...)), ErrInvalidSignature)

		// As for HMACVerifier, the signature is the MAC and not its spelling:
		// base64 has bits at the end that decode to nothing.
		altered := changedCharacter(t, signature)
		err = verifier.Verify(T.Context(), signedHeaders(TwilioSignatureHeader, altered), body)

		mac, decodeErr := base64.StdEncoding.DecodeString(signature)
		must.NoError(t, decodeErr)

		if got, alteredErr := base64.StdEncoding.DecodeString(altered); alteredErr == nil && bytes.Equal(got, mac) {
			test.NoError(t, err)

			return
		}

		test.ErrorIs(t, err, ErrInvalidSignature)
	})
}
