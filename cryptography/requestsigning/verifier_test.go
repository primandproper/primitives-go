package requestsigning

import (
	"bytes"
	"context"
	"io"
	"net/http"
	"net/http/httptest"
	"strings"
	"testing"
	"time"

	platformerrors "github.com/primandproper/primitives-go/v3/errors"

	"github.com/shoenig/test"
	"github.com/shoenig/test/must"
)

// inboundRequest builds what a server hands a Verifier: a request carrying body
// and, when signed is true, a valid v2 signature.
//
// GetBody is set explicitly, because httptest.NewRequest does not set one and
// the contract requestsigning/http's middleware guarantees is a replayable
// body. A fixture without it would be testing the middleware's bug rather than
// the middleware.
func inboundRequest(t *testing.T, keyring Keyring, body []byte, at time.Time, signed bool) *http.Request {
	t.Helper()

	req := httptest.NewRequestWithContext(t.Context(), http.MethodPost, "/callbacks/payments", bytes.NewReader(body))
	req.GetBody = func() (io.ReadCloser, error) { return io.NopCloser(bytes.NewReader(body)), nil }

	if signed {
		signer, err := NewSigner(StaticKeyring(keyring), WithClock(fixedClock(at)))
		must.NoError(t, err)
		must.NoError(t, signer.SignRequest(t.Context(), req))
	}

	return req
}

func TestNewVerifier(T *testing.T) {
	T.Parallel()

	keyring := Keyring{Current: []byte("secret")}

	T.Run("standard", func(t *testing.T) {
		t.Parallel()

		verifier, err := NewVerifier(StaticKeyring(keyring), WithVerificationTime(signingTime))
		must.NoError(t, err)

		test.EqOp(t, SchemeV2, verifier.Scheme())
		test.NoError(t, verifier.VerifyRequest(t.Context(), inboundRequest(t, keyring, testBody, signingTime, true)))
	})

	// The verifier reads the body and leaves it there, so the handler behind it
	// sees the bytes that were verified rather than an empty reader.
	T.Run("leaves the body readable", func(t *testing.T) {
		t.Parallel()

		verifier, err := NewVerifier(StaticKeyring(keyring), WithVerificationTime(signingTime))
		must.NoError(t, err)

		req := inboundRequest(t, keyring, testBody, signingTime, true)
		must.NoError(t, verifier.VerifyRequest(t.Context(), req))

		remaining, err := io.ReadAll(req.Body)
		must.NoError(t, err)
		test.Eq(t, testBody, remaining)
	})

	// A missing header is the same answer as a wrong one. Separating them tells
	// a prober which header this endpoint reads.
	T.Run("an unsigned request is an invalid one", func(t *testing.T) {
		t.Parallel()

		verifier, err := NewVerifier(StaticKeyring(keyring), WithVerificationTime(signingTime))
		must.NoError(t, err)

		test.ErrorIs(t,
			verifier.VerifyRequest(t.Context(), inboundRequest(t, keyring, testBody, signingTime, false)),
			ErrInvalidSignature,
		)
	})

	// And it is refused before the body is touched, so an unsigned flood costs
	// nothing proportional to what it carried.
	T.Run("an unsigned request is refused before its body is read", func(t *testing.T) {
		t.Parallel()

		verifier, err := NewVerifier(StaticKeyring(keyring), WithVerificationTime(signingTime))
		must.NoError(t, err)

		read := false
		req := httptest.NewRequestWithContext(t.Context(), http.MethodPost, "/callbacks/payments",
			io.NopCloser(readerFunc(func([]byte) (int, error) {
				read = true

				return 0, io.EOF
			})))
		req.GetBody = nil

		test.ErrorIs(t, verifier.VerifyRequest(t.Context(), req), ErrInvalidSignature)
		test.False(t, read)
	})

	T.Run("rejects a tampered body", func(t *testing.T) {
		t.Parallel()

		verifier, err := NewVerifier(StaticKeyring(keyring), WithVerificationTime(signingTime))
		must.NoError(t, err)

		req := inboundRequest(t, keyring, testBody, signingTime, true)
		req.Body = io.NopCloser(strings.NewReader(`{"id":"abc","amount":999}`))
		req.GetBody = nil

		test.ErrorIs(t, verifier.VerifyRequest(t.Context(), req), ErrInvalidSignature)
	})

	T.Run("honors the configured tolerance", func(t *testing.T) {
		t.Parallel()

		tight, err := NewVerifier(StaticKeyring(keyring),
			WithVerificationTime(signingTime.Add(30*time.Minute)))
		must.NoError(t, err)

		test.ErrorIs(t,
			tight.VerifyRequest(t.Context(), inboundRequest(t, keyring, testBody, signingTime, true)),
			ErrStaleSignature,
		)

		loose, err := NewVerifier(StaticKeyring(keyring),
			WithVerificationTime(signingTime.Add(30*time.Minute)),
			WithTolerance(time.Hour))
		must.NoError(t, err)

		test.NoError(t, loose.VerifyRequest(t.Context(), inboundRequest(t, keyring, testBody, signingTime, true)))
	})

	// The verifier re-reads its keyring too, so a receiver picks up its own
	// rotation without a restart.
	T.Run("re-reads the keyring per request", func(t *testing.T) {
		t.Parallel()

		trusted := Keyring{Current: []byte("first")}

		verifier, err := NewVerifier(
			KeySourceFunc(func(context.Context) (Keyring, error) { return trusted, nil }),
			WithVerificationTime(signingTime),
		)
		must.NoError(t, err)

		second := Keyring{Current: []byte("second")}

		test.ErrorIs(t,
			verifier.VerifyRequest(t.Context(), inboundRequest(t, second, testBody, signingTime, true)),
			ErrInvalidSignature,
		)

		trusted = second

		test.NoError(t, verifier.VerifyRequest(t.Context(), inboundRequest(t, second, testBody, signingTime, true)))
	})

	T.Run("reports a key source it could not read", func(t *testing.T) {
		t.Parallel()

		boom := platformerrors.New("the store is down")

		verifier, err := NewVerifier(KeySourceFunc(func(context.Context) (Keyring, error) { return Keyring{}, boom }))
		must.NoError(t, err)

		test.ErrorIs(t,
			verifier.VerifyRequest(t.Context(), inboundRequest(t, keyring, testBody, time.Now(), true)),
			boom,
		)
	})

	T.Run("reports a body it could not read", func(t *testing.T) {
		t.Parallel()

		boom := platformerrors.New("the client hung up")

		verifier, err := NewVerifier(StaticKeyring(keyring), WithVerificationTime(signingTime))
		must.NoError(t, err)

		req := inboundRequest(t, keyring, testBody, signingTime, true)
		req.GetBody = func() (io.ReadCloser, error) { return nil, boom }

		test.ErrorIs(t, verifier.VerifyRequest(t.Context(), req), boom)
	})

	T.Run("rejects its own bad inputs", func(t *testing.T) {
		t.Parallel()

		_, err := NewVerifier(nil)
		test.ErrorIs(t, err, ErrNilKeySource)

		verifier, err := NewVerifier(StaticKeyring(keyring))
		must.NoError(t, err)

		test.ErrorIs(t, verifier.VerifyRequest(t.Context(), nil), platformerrors.ErrNilInputParameter)
	})
}

// captured is a request as an attacker holds it: a signature that was good for
// one request, moved onto another with the same body.
func captured(t *testing.T, signature, method, url, body string) *http.Request {
	t.Helper()

	req := httptest.NewRequestWithContext(t.Context(), method, url, strings.NewReader(body))
	req.Header.Set(SignatureHeader, signature)

	return req
}

func TestKeyringVerifier_BindsTheRequest(T *testing.T) {
	T.Parallel()

	keys := StaticKeyring(Keyring{Current: []byte("secret")})

	// sign returns the header a default signer puts on the request described.
	sign := func(t *testing.T, method, url, body string, opts ...Option) string {
		t.Helper()

		signer, err := NewSigner(keys, append([]Option{WithClock(fixedClock(signingTime))}, opts...)...)
		must.NoError(t, err)

		req, err := http.NewRequestWithContext(t.Context(), method, url, strings.NewReader(body))
		must.NoError(t, err)
		must.NoError(t, signer.SignRequest(t.Context(), req))

		return req.Header.Get(SignatureHeader)
	}

	build := func(t *testing.T, opts ...Option) *KeyringVerifier {
		t.Helper()

		verifier, err := NewVerifier(keys, append([]Option{WithVerificationTime(signingTime)}, opts...)...)
		must.NoError(t, err)

		return verifier
	}

	T.Run("a signature is good for one method, host, path and query", func(t *testing.T) {
		t.Parallel()

		const (
			url  = "https://api.internal/accounts/1/credit?amount=5"
			body = `{"id":1}`
		)

		signature := sign(t, http.MethodPost, url, body)
		verifier := build(t)

		must.NoError(t, verifier.VerifyRequest(t.Context(), captured(t, signature, http.MethodPost, url, body)))

		for name, req := range map[string]*http.Request{
			"method":        captured(t, signature, http.MethodDelete, url, body),
			"host":          captured(t, signature, http.MethodPost, "https://other.internal/accounts/1/credit?amount=5", body),
			"port":          captured(t, signature, http.MethodPost, "https://api.internal:8443/accounts/1/credit?amount=5", body),
			"path":          captured(t, signature, http.MethodPost, "https://api.internal/accounts/2/credit?amount=5", body),
			"path encoding": captured(t, signature, http.MethodPost, "https://api.internal/accounts%2F1/credit?amount=5", body),
			"query":         captured(t, signature, http.MethodPost, "https://api.internal/accounts/1/credit?amount=500", body),
			"no query":      captured(t, signature, http.MethodPost, "https://api.internal/accounts/1/credit", body),
			"body":          captured(t, signature, http.MethodPost, url, `{"id":2}`),
			"everything":    captured(t, signature, http.MethodDelete, "https://other.internal/accounts/1?force=true", body),
		} {
			test.ErrorIs(t, verifier.VerifyRequest(t.Context(), req), ErrInvalidSignature, test.Sprint(name))
		}
	})

	T.Run("a bodyless GET is good for that GET alone", func(t *testing.T) {
		t.Parallel()

		signature := sign(t, http.MethodGet, "https://api.internal/ping", "")
		verifier := build(t)

		must.NoError(t, verifier.VerifyRequest(t.Context(), captured(t, signature, http.MethodGet, "https://api.internal/ping", "")))

		for _, url := range []string{
			"https://api.internal/secrets",
			"https://api.internal/ping?all=true",
			"https://other.internal/ping",
		} {
			test.ErrorIs(t,
				verifier.VerifyRequest(t.Context(), captured(t, signature, http.MethodGet, url, "")),
				ErrInvalidSignature, test.Sprint(url))
		}
	})

	T.Run("v1 is accepted only when asked for", func(t *testing.T) {
		t.Parallel()

		const url = "https://api.internal/thing"

		v1 := sign(t, http.MethodPost, url, "body", WithScheme(SchemeV1))
		v2 := sign(t, http.MethodPost, url, "body")
		relabelled := SchemeV2 + strings.TrimPrefix(v1, SchemeV1)
		downgraded := SchemeV1 + strings.TrimPrefix(v2, SchemeV2)

		onlyV2 := build(t)
		onlyV1 := build(t, WithScheme(SchemeV1))
		both := build(t, WithScheme(SchemeV2, SchemeV1))

		test.EqOp(t, "v2,v1", both.Scheme())

		check := func(verifier *KeyringVerifier, signature string) error {
			return verifier.VerifyRequest(t.Context(), captured(t, signature, http.MethodPost, url, "body"))
		}

		test.NoError(t, check(onlyV2, v2))
		test.ErrorIs(t, check(onlyV2, v1), ErrInvalidSignature)

		test.NoError(t, check(onlyV1, v1))
		test.ErrorIs(t, check(onlyV1, v2), ErrInvalidSignature)

		test.NoError(t, check(both, v1))
		test.NoError(t, check(both, v2))

		// The scheme is inside the MAC, so changing the label does not help.
		for _, verifier := range []*KeyringVerifier{onlyV2, onlyV1, both} {
			test.ErrorIs(t, check(verifier, relabelled), ErrInvalidSignature)
			test.ErrorIs(t, check(verifier, downgraded), ErrInvalidSignature)
		}
	})

	T.Run("a public host refuses every other", func(t *testing.T) {
		t.Parallel()

		verifier := build(t, WithPublicHosts("API.example.com", "alt.example.com:8443"))

		for url, want := range map[string]error{
			"https://api.example.com/x":      nil,
			"https://alt.example.com:8443/x": nil,
			"https://alt.example.com/x":      ErrInvalidSignature,
			"https://other.example.com/x":    ErrInvalidSignature,
			"http://10.0.0.7:8080/x":         ErrInvalidSignature,
		} {
			// Signed for the host it is sent to, so only the option refuses it.
			signature := sign(t, http.MethodGet, url, "")
			test.ErrorIs(t, verifier.VerifyRequest(t.Context(), captured(t, signature, http.MethodGet, url, "")), want, test.Sprint(url))
		}
	})

	// v1 says nothing about the host, but the verifier still knows its own.
	T.Run("a public host applies to v1 as well", func(t *testing.T) {
		t.Parallel()

		verifier := build(t, WithScheme(SchemeV1), WithPublicHosts("api.example.com"))
		signature := sign(t, http.MethodGet, "https://api.example.com/x", "", WithScheme(SchemeV1))

		test.NoError(t, verifier.VerifyRequest(t.Context(), captured(t, signature, http.MethodGet, "https://api.example.com/x", "")))
		test.ErrorIs(t,
			verifier.VerifyRequest(t.Context(), captured(t, signature, http.MethodGet, "https://other.example.com/x", "")),
			ErrInvalidSignature)
	})

	// The proxy took the TLS off, so the verifier sees plain HTTP and a Host
	// carrying the port the client spelled out.
	T.Run("a public host survives TLS termination", func(t *testing.T) {
		t.Parallel()

		signature := sign(t, http.MethodGet, "https://api.example.com:443/x", "")
		req := captured(t, signature, http.MethodGet, "/x", "")
		req.Host = "api.example.com:443"

		test.NoError(t, build(t, WithPublicHosts("api.example.com")).VerifyRequest(t.Context(), req))
	})

	T.Run("middleware that rewrote the URL does not matter", func(t *testing.T) {
		t.Parallel()

		signature := sign(t, http.MethodGet, "http://api.internal/v1/thing?a=b", "")

		var err error

		handler := http.StripPrefix("/v1", http.HandlerFunc(func(_ http.ResponseWriter, req *http.Request) {
			test.EqOp(t, "/thing", req.URL.Path)
			err = build(t).VerifyRequest(req.Context(), req)
		}))

		handler.ServeHTTP(httptest.NewRecorder(), captured(t, signature, http.MethodGet, "http://api.internal/v1/thing?a=b", ""))
		test.NoError(t, err)
	})

	T.Run("a request with no readable target is an invalid one", func(t *testing.T) {
		t.Parallel()

		signature := sign(t, http.MethodGet, "http://api.internal/", "")

		noHost := captured(t, signature, http.MethodGet, "/", "")
		noHost.Host = ""
		test.ErrorIs(t, build(t).VerifyRequest(t.Context(), noHost), ErrInvalidSignature)

		noURL := captured(t, signature, http.MethodGet, "/", "")
		noURL.RequestURI, noURL.URL = "", nil
		test.ErrorIs(t, build(t).VerifyRequest(t.Context(), noURL), ErrInvalidSignature)
	})

	T.Run("rejects options it cannot act on", func(t *testing.T) {
		t.Parallel()

		for name, opt := range map[string]Option{"unknown": WithScheme("v3"), "none": WithScheme()} {
			_, err := NewVerifier(keys, opt)
			test.ErrorIs(t, err, ErrInvalidScheme, test.Sprint(name))
		}

		// An empty list must not read as "any host".
		_, err := NewVerifier(keys, WithPublicHosts())
		test.ErrorIs(t, err, ErrInvalidPublicHost)

		for _, host := range []string{"", ":443", "https://api.example.com", "api.example.com/x", "*.example.com", "a b"} {
			_, err = NewVerifier(keys, WithPublicHosts(host))
			test.ErrorIs(t, err, ErrInvalidPublicHost, test.Sprint(host))
		}
	})
}

// readerFunc adapts a function to io.Reader, for asserting that a body was not
// touched.
type readerFunc func([]byte) (int, error)

func (f readerFunc) Read(p []byte) (int, error) { return f(p) }

// A signer and a verifier built from the same key source agree, which is the
// property every other test in this package is a special case of.
func TestSignerVerifierRoundTrip(T *testing.T) {
	T.Parallel()

	T.Run("standard", func(t *testing.T) {
		t.Parallel()

		keys := StaticKeyring(Keyring{Current: []byte("shared")})

		signer, err := NewSigner(keys, WithClock(fixedClock(signingTime)))
		must.NoError(t, err)

		verifier, err := NewVerifier(keys, WithVerificationTime(signingTime))
		must.NoError(t, err)

		// One request, signed on the way out and checked on the way in. Neither
		// side is told which header carries the proof, and neither side is
		// handed the body separately from the request that holds it.
		req := outboundRequest(t, testBody)
		must.NoError(t, signer.SignRequest(t.Context(), req))

		test.NoError(t, verifier.VerifyRequest(t.Context(), req))
	})
}

func TestRequestBody(T *testing.T) {
	T.Parallel()

	T.Run("rewinds through GetBody", func(t *testing.T) {
		t.Parallel()

		req := outboundRequest(t, testBody)

		first, err := RequestBody(req)
		must.NoError(t, err)
		test.Eq(t, testBody, first)

		// Twice, because a signer reads it and then a transport sends it.
		second, err := RequestBody(req)
		must.NoError(t, err)
		test.Eq(t, testBody, second)
	})

	// Without GetBody there is nothing to rewind, so the read consumes — which
	// is why both callers in this module set one.
	T.Run("consumes a body that cannot be rewound", func(t *testing.T) {
		t.Parallel()

		req := outboundRequest(t, testBody)
		req.GetBody = nil

		first, err := RequestBody(req)
		must.NoError(t, err)
		test.Eq(t, testBody, first)

		second, err := RequestBody(req)
		must.NoError(t, err)
		test.SliceEmpty(t, second)
	})

	T.Run("a request with no body reads as no bytes", func(t *testing.T) {
		t.Parallel()

		test.Nil(t, mustBody(t, httptest.NewRequestWithContext(t.Context(), http.MethodGet, "/ping", http.NoBody)))

		bodiless := httptest.NewRequestWithContext(t.Context(), http.MethodGet, "/ping", http.NoBody)
		bodiless.Body = nil

		test.Nil(t, mustBody(t, bodiless))
	})

	T.Run("rejects a nil request", func(t *testing.T) {
		t.Parallel()

		_, err := RequestBody(nil)
		test.ErrorIs(t, err, platformerrors.ErrNilInputParameter)
	})
}

// mustBody reads a request's body, failing the test rather than the caller.
func mustBody(t *testing.T, req *http.Request) []byte {
	t.Helper()

	body, err := RequestBody(req)
	must.NoError(t, err)

	return body
}
