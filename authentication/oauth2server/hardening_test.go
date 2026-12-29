package oauth2server_test

import (
	"context"
	"io"
	"net/http"
	"net/http/httptest"
	"net/url"
	"strings"
	"testing"

	"github.com/primandproper/primitives-go/v3/authentication/oauth2server"

	"github.com/shoenig/test"
	"github.com/shoenig/test/must"
)

// requireUnframeable checks the headers every page /authorize draws carries.
func requireUnframeable(t *testing.T, res *http.Response) {
	t.Helper()

	test.EqOp(t, "frame-ancestors 'none'", res.Header.Get("Content-Security-Policy"))
	test.EqOp(t, "DENY", res.Header.Get("X-Frame-Options"))
	test.EqOp(t, "no-referrer", res.Header.Get("Referrer-Policy"))
}

func TestAuthorize_BodyParameters(T *testing.T) {
	T.Parallel()

	// hostile is a login whose body also names every protocol parameter.
	hostile := func() url.Values {
		form := login()
		form.Set("client_id", "someone-else")
		form.Set("redirect_uri", "https://attacker.example/cb")
		form.Set("response_type", "token")
		form.Set("scope", "admin write")
		form.Set("state", "fromBody")
		form.Set("resource", "https://other.example")
		form.Set("code_challenge", oauth2server.S256Challenge(strings.Repeat("z", 43)))
		form.Set("code_challenge_method", "plain")

		return form
	}

	T.Run("the issued code reflects the query only", func(t *testing.T) {
		t.Parallel()

		h := newHarness(t)
		reg := h.registerConfidential()

		params := authorizeParams(reg.ClientID)
		params.Del("scope")

		res := h.authorize(params, hostile())
		code := h.codeFrom(res)

		location, err := url.Parse(res.Header.Get("Location"))
		must.NoError(t, err)
		test.EqOp(t, "client.example", location.Host)
		test.EqOp(t, "opaque-state", location.Query().Get("state"))

		// Redeeming proves the client and the challenge were the query's.
		tokens := h.redeem(reg, code)
		must.EqOp(t, http.StatusOK, tokens.status)

		access, err := h.server.Authenticate(t.Context(), tokens.AccessToken)
		must.NoError(t, err)
		test.SliceEmpty(t, access.Scopes)
		test.Eq(t, []string{testResource}, access.Audience)
	})

	T.Run("a parameter only the body carries is absent", func(t *testing.T) {
		t.Parallel()

		h := newHarness(t)
		reg := h.registerConfidential()

		res := h.authorize(url.Values{}, authorizeParams(reg.ClientID))
		test.EqOp(t, http.StatusBadRequest, res.StatusCode)
		test.StrContains(t, readBody(t, res), "client_id is required")
	})

	T.Run("the authenticator's form agrees with the query", func(t *testing.T) {
		t.Parallel()

		var seen url.Values

		h := newHarnessWith(t, oauth2server.SubjectAuthenticatorFunc(
			func(_ context.Context, req *http.Request) (*oauth2server.Subject, error) {
				seen = req.Form
				subject := testSubject()

				return &subject, nil
			}))
		reg := h.registerConfidential()

		params := authorizeParams(reg.ClientID)
		params.Del("scope")

		h.codeFrom(h.authorize(params, hostile()))

		for param, values := range params {
			test.Eq(t, values, seen[param])
		}

		test.False(t, seen.Has("scope"))
		test.EqOp(t, testUsername, seen.Get(oauth2server.FieldUsername))
	})
}

// countingReader counts what is read from it.
type countingReader struct {
	from io.Reader
	read int
}

func (r *countingReader) Read(p []byte) (int, error) {
	n, err := r.from.Read(p)
	r.read += n

	return n, err
}

func TestServer_BodyLimit(T *testing.T) {
	T.Parallel()

	for _, path := range []string{oauth2server.PathAuthorize, oauth2server.PathToken} {
		T.Run(path+" refuses a body over the limit without reading it all", func(t *testing.T) {
			t.Parallel()

			const size = 4 << 20

			h := newHarness(t)
			body := &countingReader{from: strings.NewReader("a=" + strings.Repeat("a", size))}

			req := httptest.NewRequestWithContext(t.Context(), http.MethodPost, path, body)
			req.Header.Set("Content-Type", formContentType)

			recorder := httptest.NewRecorder()
			h.server.Handler().ServeHTTP(recorder, req)

			test.EqOp(t, http.StatusRequestEntityTooLarge, recorder.Code)
			test.StrContains(t, recorder.Body.String(), oauth2server.ErrorCodeInvalidRequest)
			test.Less(t, 2*oauth2server.MaxFormBodyBytes, body.read)
		})

		T.Run(path+" reads a body at the limit", func(t *testing.T) {
			t.Parallel()

			h := newHarness(t)
			body := "a=" + strings.Repeat("a", oauth2server.MaxFormBodyBytes-len("a="))

			// Refused for what it does not say rather than for its size.
			res := h.do(http.MethodPost, path, formContentType, strings.NewReader(body))
			test.NotEq(t, http.StatusRequestEntityTooLarge, res.StatusCode)
			test.StrNotContains(t, readBody(t, res), "malformed")
		})
	}
}

func TestAuthorize_PageHeaders(T *testing.T) {
	T.Parallel()

	bare := oauth2server.WithLoginRenderer(oauth2server.LoginRendererFunc(
		func(_ context.Context, res http.ResponseWriter, _ oauth2server.LoginView) {
			res.WriteHeader(http.StatusOK)
		}))

	for name, opts := range map[string][]oauth2server.Option{
		"the default renderer": nil,
		"a custom renderer":    {bare},
	} {
		T.Run(name, func(t *testing.T) {
			t.Parallel()

			h := newHarness(t, opts...)
			params := authorizeParams(h.registerConfidential().ClientID)

			requireUnframeable(t, h.authorizeGet(params, nil))

			// The form drawn again after a failed login.
			requireUnframeable(t, h.authorize(params, url.Values{}))
		})
	}

	T.Run("a fault shown in the browser", func(t *testing.T) {
		t.Parallel()

		requireUnframeable(t, newHarness(t).get(oauth2server.PathAuthorize))
	})
}
