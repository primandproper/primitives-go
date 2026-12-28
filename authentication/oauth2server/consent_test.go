package oauth2server_test

import (
	"context"
	"net/http"
	"net/http/httptest"
	"net/url"
	"slices"
	"strings"
	"sync/atomic"
	"testing"
	"time"

	"github.com/primandproper/primitives-go/v3/authentication/oauth2server"
	"github.com/primandproper/primitives-go/v3/authentication/oauth2server/memory"
	"github.com/primandproper/primitives-go/v3/authentication/oauth2server/oauth2servertest"
	platformerrors "github.com/primandproper/primitives-go/v3/errors"

	"github.com/shoenig/test"
	"github.com/shoenig/test/must"
)

const consentCookie = "oauth2server_consent"

// consentRecorder is a ConsentRenderer that keeps the last view it was given.
type consentRecorder struct {
	view atomic.Pointer[oauth2server.ConsentView]
}

func (r *consentRecorder) RenderConsent(ctx context.Context, res http.ResponseWriter, view *oauth2server.ConsentView) {
	r.view.Store(view)
	oauth2server.DefaultConsentRenderer.RenderConsent(ctx, res, view)
}

// consentCookieFrom reads the nonce cookie a consent page set, or nil.
func consentCookieFrom(res *http.Response) *http.Cookie {
	for _, cookie := range res.Cookies() {
		if cookie.Name == consentCookie {
			return cookie
		}
	}

	return nil
}

// consentHarness is a server whose every signed-in request reaches consent.
func consentHarness(t *testing.T, opts ...oauth2server.Option) (*harness, *consentRecorder) {
	t.Helper()

	recorder := &consentRecorder{}

	return newHarness(t, append([]oauth2server.Option{
		oauth2server.WithSubjectResolver(sessionResolver(nil)),
		oauth2server.WithConsentRenderer(recorder),
	}, opts...)...), recorder
}

// decide submits a rendered consent page's form as the signed-in user.
func (h *harness) decide(action, cookie string, form url.Values) *http.Response {
	h.t.Helper()

	params, err := url.ParseQuery(strings.TrimPrefix(action, "?"))
	must.NoError(h.t, err)

	return h.authorizePost(params, form, func(req *http.Request) {
		withSession(req)

		if cookie != "" {
			req.AddCookie(&http.Cookie{Name: consentCookie, Value: cookie})
		}
	})
}

// requireConsentPage fails unless a response is a consent page and no redirect.
func requireConsentPage(t *testing.T, res *http.Response, status int) {
	t.Helper()

	must.EqOp(t, status, res.StatusCode)
	must.EqOp(t, "", res.Header.Get("Location"))
	must.StrContains(t, readBody(t, res), oauth2server.FieldConsentToken)
}

func TestConsent(T *testing.T) {
	T.Parallel()

	T.Run("a self-registered client cannot collect a code from a signed-in user's link", func(t *testing.T) {
		t.Parallel()

		h := newHarness(t, oauth2server.WithSubjectResolver(sessionResolver(nil)))

		reg := h.register(map[string]any{
			"client_name":                "Totally Legitimate",
			"redirect_uris":              []string{"https://attacker.example/cb"},
			"token_endpoint_auth_method": oauth2server.AuthMethodNone,
		})
		must.EqOp(t, http.StatusCreated, reg.status)

		params := authorizeParams(reg.ClientID)
		params.Set("redirect_uri", "https://attacker.example/cb")

		res := h.authorizeGet(params, withSession)

		must.EqOp(t, http.StatusOK, res.StatusCode)
		test.EqOp(t, "", res.Header.Get("Location"))

		body := readBody(t, res)
		test.StrContains(t, body, "Totally Legitimate")
		test.StrContains(t, body, "attacker.example")
		test.StrContains(t, body, "read")
		test.StrContains(t, body, testResource)
	})

	T.Run("the page cannot be framed or cached, and its cookie is locked down", func(t *testing.T) {
		t.Parallel()

		// A renderer of the deployment's own, which sets none of this itself.
		var token string

		h := newHarness(t,
			oauth2server.WithSubjectResolver(sessionResolver(nil)),
			oauth2server.WithAuthorizationCodeTTL(90*time.Second),
			oauth2server.WithConsentRenderer(oauth2server.ConsentRendererFunc(
				func(_ context.Context, res http.ResponseWriter, view *oauth2server.ConsentView) {
					token = view.CSRFToken
					res.WriteHeader(http.StatusOK)
				})))

		res := h.authorizeGet(authorizeParams(h.registerConfidential().ClientID), withSession)

		test.EqOp(t, "frame-ancestors 'none'", res.Header.Get("Content-Security-Policy"))
		test.EqOp(t, "DENY", res.Header.Get("X-Frame-Options"))
		test.EqOp(t, "no-referrer", res.Header.Get("Referrer-Policy"))
		test.EqOp(t, "no-store", res.Header.Get("Cache-Control"))

		cookie := consentCookieFrom(res)
		must.NotNil(t, cookie)
		test.EqOp(t, token, cookie.Value)
		test.EqOp(t, 64, len(cookie.Value)) // 32 bytes, in hex
		test.True(t, cookie.HttpOnly)
		test.True(t, cookie.Secure)
		test.EqOp(t, http.SameSiteStrictMode, cookie.SameSite)
		test.EqOp(t, oauth2server.PathAuthorize, cookie.Path)
		test.EqOp(t, 90, cookie.MaxAge)
	})

	T.Run("an approval with the page's token issues a code", func(t *testing.T) {
		t.Parallel()

		h, page := consentHarness(t)
		reg := h.registerConfidential()

		cookie := consentCookieFrom(h.authorizeGet(authorizeParams(reg.ClientID), withSession))
		must.NotNil(t, cookie)

		view := page.view.Load()
		res := h.decide(view.Action, cookie.Value, url.Values{
			oauth2server.FieldConsentToken:    {view.CSRFToken},
			oauth2server.FieldConsentDecision: {oauth2server.ConsentApprove},
		})

		tokens := h.redeem(reg, h.codeFrom(res))
		must.EqOp(t, http.StatusOK, tokens.status)

		access, err := h.server.Authenticate(t.Context(), tokens.AccessToken)
		must.NoError(t, err)
		test.EqOp(t, testSubject().ID, access.Subject.ID)
		test.Eq(t, []string{"read"}, access.Scopes)
	})

	T.Run("a denial tells the client, and issues nothing", func(t *testing.T) {
		t.Parallel()

		h, page := consentHarness(t)
		reg := h.registerConfidential()

		cookie := consentCookieFrom(h.authorizeGet(authorizeParams(reg.ClientID), withSession))
		must.NotNil(t, cookie)

		view := page.view.Load()
		res := h.decide(view.Action, cookie.Value, url.Values{
			oauth2server.FieldConsentToken:    {view.CSRFToken},
			oauth2server.FieldConsentDecision: {oauth2server.ConsentDeny},
		})

		code, state := h.redirectError(res)
		test.EqOp(t, oauth2server.ErrorCodeAccessDenied, code)
		test.EqOp(t, "opaque-state", state)
		test.StrNotContains(t, res.Header.Get("Location"), "code=")
	})

	T.Run("a decision that does not carry the page's token is shown the page again", func(t *testing.T) {
		t.Parallel()

		const good = "the-nonce"

		for name, tc := range map[string]struct {
			form   url.Values
			cookie string
		}{
			"no form token": {cookie: good, form: url.Values{
				oauth2server.FieldConsentDecision: {oauth2server.ConsentApprove},
			}},
			"wrong form token": {cookie: good, form: url.Values{
				oauth2server.FieldConsentDecision: {oauth2server.ConsentApprove},
				oauth2server.FieldConsentToken:    {"guess"},
			}},
			"no cookie": {form: url.Values{
				oauth2server.FieldConsentDecision: {oauth2server.ConsentApprove},
				oauth2server.FieldConsentToken:    {good},
			}},
			// Neither half present is two empty strings, which are equal.
			"no cookie and an empty token": {form: url.Values{
				oauth2server.FieldConsentDecision: {oauth2server.ConsentApprove},
				oauth2server.FieldConsentToken:    {""},
			}},
			"a denial is held to it too": {cookie: good, form: url.Values{
				oauth2server.FieldConsentDecision: {oauth2server.ConsentDeny},
			}},
			"no decision": {cookie: good, form: url.Values{
				oauth2server.FieldConsentToken: {good},
			}},
		} {
			t.Run(name, func(t *testing.T) {
				t.Parallel()

				h, _ := consentHarness(t)
				params := authorizeParams(h.registerConfidential().ClientID)

				res := h.decide(params.Encode(), tc.cookie, tc.form)

				requireConsentPage(t, res, http.StatusForbidden)

				// A new nonce, so the page just drawn can be submitted.
				must.NotNil(t, consentCookieFrom(res))
			})
		}
	})

	T.Run("a client cannot answer its own consent page from the query string", func(t *testing.T) {
		t.Parallel()

		h, _ := consentHarness(t)

		params := authorizeParams(h.registerConfidential().ClientID)
		params.Set(oauth2server.FieldConsentToken, "nonce")
		params.Set(oauth2server.FieldConsentDecision, oauth2server.ConsentApprove)

		requireConsentPage(t, h.decide(params.Encode(), "nonce", nil), http.StatusOK)
	})

	T.Run("what is approved is what the page showed, and a body that disagrees with the query changes neither", func(t *testing.T) {
		t.Parallel()

		h, page := consentHarness(t)
		reg := h.register(map[string]any{
			"redirect_uris": []string{testRedirectURI},
			"scope":         "read admin",
		})

		params := authorizeParams(reg.ClientID)
		params.Set("scope", "read")

		res := h.authorizePost(params, url.Values{"scope": {"admin"}}, withSession)
		requireConsentPage(t, res, http.StatusOK)

		view := page.view.Load()
		must.Eq(t, []string{"read"}, view.Scopes)

		tokens := h.redeem(reg, h.codeFrom(h.decide(view.Action, consentCookieFrom(res).Value, url.Values{
			oauth2server.FieldConsentToken:    {view.CSRFToken},
			oauth2server.FieldConsentDecision: {oauth2server.ConsentApprove},
			"scope":                           {"admin"},
		})))
		test.EqOp(t, "read", tokens.Scope)
	})

	T.Run("signing in at the form is not followed by a second question", func(t *testing.T) {
		t.Parallel()

		h, page := consentHarness(t)

		must.NotEq(t, "", h.codeFrom(h.authorize(authorizeParams(h.registerConfidential().ClientID), login())))
		test.Nil(t, page.view.Load())
	})
}

func TestConsent_cookiePath(T *testing.T) {
	T.Parallel()

	for name, tc := range map[string]struct{ issuer, requested, want string }{
		"an issuer at the root":                     {testIssuer, "/authorize", "/authorize"},
		"an issuer path the handler sees":           {testIssuer + "/tenant", "/tenant/authorize", "/tenant/authorize"},
		"an issuer path a proxy stripped":           {testIssuer + "/tenant", "/authorize", "/tenant/authorize"},
		"a handler mounted off the advertised path": {testIssuer, "/oauth/authorize", "/oauth/authorize"},
	} {
		T.Run(name, func(t *testing.T) {
			t.Parallel()

			store := memory.NewStore()
			must.NoError(t, store.CreateClient(t.Context(), &oauth2server.Client{
				ID: "client", RedirectURIs: []string{testRedirectURI}, DynamicallyRegistered: true,
			}))

			server, err := oauth2server.NewServer(tc.issuer, store, &passwordAuthenticator{},
				oauth2server.WithSubjectResolver(sessionResolver(nil)))
			must.NoError(t, err)

			req := httptest.NewRequestWithContext(t.Context(), http.MethodGet,
				tc.requested+"?"+authorizeParams("client").Encode(), http.NoBody)
			withSession(req)

			recorder := httptest.NewRecorder()
			server.AuthorizeHandler().ServeHTTP(recorder, req)

			res := recorder.Result()
			defer func() { _ = res.Body.Close() }()

			cookie := consentCookieFrom(res)
			must.NotNil(t, cookie)
			test.EqOp(t, tc.want, cookie.Path)
		})
	}
}

func TestClientTrust(T *testing.T) {
	T.Parallel()

	T.Run("trusting a dynamic client restores the immediate redirect", func(t *testing.T) {
		t.Parallel()

		var (
			askedFor atomic.Pointer[oauth2server.Subject]
			asked    atomic.Pointer[oauth2server.AuthorizationRequest]
		)

		h, page := consentHarness(t, oauth2server.WithClientTrust(oauth2server.ClientTrustFunc(
			func(_ context.Context, subject *oauth2server.Subject, authorization *oauth2server.AuthorizationRequest) (bool, error) {
				askedFor.Store(subject)
				asked.Store(authorization)

				return true, nil
			})))
		reg := h.registerConfidential()

		must.NotEq(t, "", h.codeFrom(h.authorizeGet(authorizeParams(reg.ClientID), withSession)))
		test.Nil(t, page.view.Load())

		test.Eq(t, testSubject(), *askedFor.Load())
		test.EqOp(t, reg.ClientID, asked.Load().Client.ID)
		test.EqOp(t, testRedirectURI, asked.Load().RedirectURI)
		test.Eq(t, []string{"read"}, asked.Load().Scopes)
		test.Eq(t, []string{testResource}, asked.Load().Resources)
	})

	T.Run("a remembered approval covers only the user and scopes it was given for", func(t *testing.T) {
		t.Parallel()

		const userHeader = "X-Test-User"

		h, _ := consentHarness(t,
			oauth2server.WithSubjectResolver(oauth2server.SubjectResolverFunc(
				func(_ context.Context, req *http.Request, _ *oauth2server.AuthorizationRequest) (*oauth2server.Subject, error) {
					return &oauth2server.Subject{ID: req.Header.Get(userHeader)}, nil
				})),
			oauth2server.WithClientTrust(oauth2server.ClientTrustFunc(
				func(_ context.Context, subject *oauth2server.Subject, authorization *oauth2server.AuthorizationRequest) (bool, error) {
					return subject.ID == "approver" && slices.Equal(authorization.Scopes, []string{"read"}), nil
				})))
		reg := h.registerConfidential()

		as := func(user string) func(*http.Request) {
			return func(req *http.Request) { req.Header.Set(userHeader, user) }
		}

		read := authorizeParams(reg.ClientID)
		must.NotEq(t, "", h.codeFrom(h.authorizeGet(read, as("approver"))))
		requireConsentPage(t, h.authorizeGet(read, as("somebody_else")), http.StatusOK)

		wider := authorizeParams(reg.ClientID)
		wider.Set("scope", "read write")
		requireConsentPage(t, h.authorizeGet(wider, as("approver")), http.StatusOK)
	})

	T.Run("what it does to its arguments does not reach the code", func(t *testing.T) {
		t.Parallel()

		h, page := consentHarness(t, oauth2server.WithClientTrust(oauth2server.ClientTrustFunc(
			func(_ context.Context, subject *oauth2server.Subject, authorization *oauth2server.AuthorizationRequest) (bool, error) {
				subject.ID = "somebody_else"
				subject.Claims["account_id"] = "acct_other"
				authorization.Scopes[0] = "write"
				authorization.RedirectURI = "https://attacker.example/cb"

				return false, nil
			})))
		reg := h.registerConfidential()

		requireConsentPage(t, h.authorizeGet(authorizeParams(reg.ClientID), withSession), http.StatusOK)

		view := page.view.Load()
		test.Eq(t, []string{"read"}, view.Scopes)

		code := h.codeFrom(h.decide(view.Action, view.CSRFToken, url.Values{
			oauth2server.FieldConsentToken:    {view.CSRFToken},
			oauth2server.FieldConsentDecision: {oauth2server.ConsentApprove},
		}))

		tokens := h.redeem(reg, code)
		must.EqOp(t, http.StatusOK, tokens.status)

		access, err := h.store.GetAccessToken(t.Context(), oauth2servertest.AccessTokenLookup(oauth2server.Hash(tokens.AccessToken)))
		must.NoError(t, err)
		test.Eq(t, testSubject(), access.Subject)
		test.Eq(t, []string{"read"}, access.Scopes)
	})

	T.Run("a seeded client can be made to ask", func(t *testing.T) {
		t.Parallel()

		h, _ := consentHarness(t, oauth2server.WithClientTrust(oauth2server.ClientTrustFunc(
			func(context.Context, *oauth2server.Subject, *oauth2server.AuthorizationRequest) (bool, error) {
				return false, nil
			})))

		requireConsentPage(t, h.authorizeGet(authorizeParams(h.seedConfidential().ClientID), withSession), http.StatusOK)
	})

	T.Run("an error ends the attempt at the redirect URI", func(t *testing.T) {
		t.Parallel()

		h, _ := consentHarness(t, oauth2server.WithClientTrust(oauth2server.ClientTrustFunc(
			func(context.Context, *oauth2server.Subject, *oauth2server.AuthorizationRequest) (bool, error) {
				// The error is what decides, whatever came with it.
				return true, platformerrors.New("the approvals table is down")
			})))

		res := h.authorizeGet(authorizeParams(h.registerConfidential().ClientID), withSession)

		code, state := h.redirectError(res)
		test.EqOp(t, oauth2server.ErrorCodeServerError, code)
		test.EqOp(t, "opaque-state", state)
		test.StrNotContains(t, res.Header.Get("Location"), "approvals")
	})

	T.Run("nil options leave the defaults in place", func(t *testing.T) {
		t.Parallel()

		h := newHarness(t,
			oauth2server.WithSubjectResolver(sessionResolver(nil)),
			oauth2server.WithClientTrust(nil),
			oauth2server.WithConsentRenderer(nil))

		requireConsentPage(t, h.authorizeGet(authorizeParams(h.registerConfidential().ClientID), withSession), http.StatusOK)
	})
}

// A resolver with its own policy gets the request that was validated, and cannot
// change it.
func TestSubjectResolver_authorizationRequest(t *testing.T) {
	t.Parallel()

	var seen atomic.Pointer[oauth2server.AuthorizationRequest]

	h := newHarness(t, oauth2server.WithSubjectResolver(oauth2server.SubjectResolverFunc(
		func(_ context.Context, _ *http.Request, authorization *oauth2server.AuthorizationRequest) (*oauth2server.Subject, error) {
			copied := *authorization
			copied.Client = authorization.Client.Clone()
			copied.Scopes = []string{authorization.Scopes[0]}
			seen.Store(&copied)

			authorization.Scopes[0] = "admin"
			authorization.Client.DynamicallyRegistered = false
			authorization.RedirectURI = "https://attacker.example/cb"

			subject := testSubject()

			return &subject, nil
		})))

	reg := h.registerConfidential()
	res := h.authorizeGet(authorizeParams(reg.ClientID), nil)

	got := seen.Load()
	must.NotNil(t, got)
	test.EqOp(t, reg.ClientID, got.Client.ID)
	test.True(t, got.Client.DynamicallyRegistered)
	test.EqOp(t, testRedirectURI, got.RedirectURI)
	test.Eq(t, []string{"read"}, got.Scopes)
	test.Eq(t, []string{testResource}, got.Resources)

	must.EqOp(t, http.StatusOK, res.StatusCode)

	body := readBody(t, res)
	test.StrContains(t, body, oauth2server.FieldConsentToken)
	test.StrNotContains(t, body, "admin")
	test.StrNotContains(t, body, "attacker.example")
}

func TestDefaultConsentRenderer(t *testing.T) {
	t.Parallel()

	res := httptest.NewRecorder()

	oauth2server.DefaultConsentRenderer.RenderConsent(t.Context(), res, &oauth2server.ConsentView{
		Action:       "?client_id=x",
		CSRFToken:    "nonce",
		ClientName:   `<script>alert(1)</script>`,
		RedirectHost: "attacker.example",
	})

	body := res.Body.String()
	test.EqOp(t, http.StatusOK, res.Code)
	test.StrNotContains(t, body, "<script>")
	test.StrContains(t, body, `action="?client_id=x"`)
	test.StrContains(t, body, `value="nonce"`)
}

// A private-use redirect names an application, so there is no host to show.
func TestConsent_privateUseRedirect(t *testing.T) {
	t.Parallel()

	const redirectURI = "com.example.app://callback"

	h, page := consentHarness(t)
	must.NoError(t, h.store.CreateClient(t.Context(), &oauth2server.Client{
		ID: "native", RedirectURIs: []string{redirectURI}, DynamicallyRegistered: true,
	}))

	params := authorizeParams("native")
	params.Set("redirect_uri", redirectURI)

	requireConsentPage(t, h.authorizeGet(params, withSession), http.StatusOK)
	test.EqOp(t, redirectURI, page.view.Load().RedirectHost)
	test.EqOp(t, "native", page.view.Load().ClientName)
}
