package requestsigning

import (
	"bufio"
	"bytes"
	"io"
	"net/http"
	"strings"
	"testing"

	"github.com/shoenig/test"
	"github.com/shoenig/test/must"
	"pgregory.net/rapid"
)

// TestProperty_KeyringSigner_SurvivesTheWire signs a request, writes it out as
// net/http would send it, reads it back as a server would, and verifies what
// came out. Signer and verifier read the target from different fields, and this
// is what says they agree for every URL a caller could build.
//
// It then changes one field of the received request, which must not verify.
func TestProperty_KeyringSigner_SurvivesTheWire(T *testing.T) {
	T.Parallel()

	keys := StaticKeyring(Keyring{Current: []byte("secret")})

	signer, err := NewSigner(keys, WithClock(fixedClock(signingTime)))
	must.NoError(T, err)

	verifier, err := NewVerifier(keys, WithVerificationTime(signingTime))
	must.NoError(T, err)

	rapid.Check(T, func(t *rapid.T) {
		method := rapid.SampledFrom([]string{"GET", "POST", "PUT", "DELETE", "patch"}).Draw(t, "method")
		host := rapid.StringMatching(`[a-zA-Z0-9]{1,8}(\.[a-z]{2,4})?(:(80|443|8080))?`).Draw(t, "host")
		path := rapid.StringMatching(`(/([a-z.~!$&'()*+,;=:@"<|é -]|%[0-9A-Fa-f]{2}){0,6}){0,4}`).Draw(t, "path")
		query := rapid.StringMatching(`(\?([a-z=&/?:@+"é]|%[0-9A-Fa-f]{2}|%z){0,12})?`).Draw(t, "query")
		body := rapid.SliceOf(rapid.Byte()).Draw(t, "body")

		req, reqErr := http.NewRequestWithContext(T.Context(), method, "http://"+host+path+query, bytes.NewReader(body))
		must.NoError(t, reqErr)
		must.NoError(t, signer.SignRequest(T.Context(), req))

		var wire bytes.Buffer
		must.NoError(t, req.Write(&wire))

		raw := wire.Bytes()
		receive := func() *http.Request {
			received, readErr := http.ReadRequest(bufio.NewReader(bytes.NewReader(raw)))
			must.NoError(t, readErr)

			return received
		}

		must.NoError(t, verifier.VerifyRequest(T.Context(), receive()))

		tampered := receive()

		switch rapid.SampledFrom([]string{"method", "host", "path", "query", "body"}).Draw(t, "tampered") {
		case "method":
			tampered.Method += "X"
		case "host":
			tampered.Host = "x" + tampered.Host
		case "path":
			tampered.RequestURI = "/x" + tampered.RequestURI
		case "query":
			if strings.Contains(tampered.RequestURI, "?") {
				tampered.RequestURI += "x"
			} else {
				tampered.RequestURI += "?x"
			}
		case "body":
			tampered.Body = io.NopCloser(bytes.NewReader(append([]byte("x"), body...)))
		}

		test.ErrorIs(t, verifier.VerifyRequest(T.Context(), tampered), ErrInvalidSignature)
	})
}
