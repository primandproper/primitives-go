package oauth2server

import (
	"context"
	"html/template"
	"net/http"
	"net/url"
	"slices"
	"strings"
	"time"

	platformerrors "github.com/primandproper/primitives-go/v3/errors"
	"github.com/primandproper/primitives-go/v3/observability"
	"github.com/primandproper/primitives-go/v3/random"
)

// The form fields a consent page posts, and the two decisions it can post.
//
// They are exported because a replacement ConsentRenderer has to post exactly
// these: this package reads the answer itself rather than handing it to a seam.
const (
	// FieldConsentToken carries ConsentView.CSRFToken back unchanged.
	FieldConsentToken = "consent_token"

	// FieldConsentDecision carries ConsentApprove or ConsentDeny.
	FieldConsentDecision = "consent_decision"

	ConsentApprove = "approve"
	ConsentDeny    = "deny"
)

// consentCookieName is the cookie half of the consent form's double submit.
const consentCookieName = "oauth2server_consent"

// consentTokenByteLength is how many random bytes the consent nonce carries.
const consentTokenByteLength = 32

// What the consent page says when it is drawn again instead of being acted on.
const (
	consentUnverifiedMessage = "This request could not be verified, or it expired. Review it and choose again."
	consentUndecidedMessage  = "Choose whether to approve or deny this request."
)

// DefaultClientTrust trusts every client that did not register itself.
//
// A client a deployment put in the store was vetted by whoever put it there. A
// client that came through /register was vetted by nobody.
var DefaultClientTrust ClientTrust = ClientTrustFunc(func(_ context.Context, _ *Subject, authorization *AuthorizationRequest) (bool, error) {
	return !authorization.Client.DynamicallyRegistered, nil
})

// DefaultConsentRenderer is the consent page this package ships: unstyled, with
// no JavaScript and no assets, like DefaultLoginRenderer. It renders through
// html/template, so the client's name is escaped rather than trusted.
var DefaultConsentRenderer ConsentRenderer = ConsentRendererFunc(renderDefaultConsent)

// consentTemplate is parsed once at init, for the reason loginTemplate is.
var consentTemplate = template.Must(template.New("oauth2server_consent").Parse(`<!doctype html>
<html lang="en">
<head>
<meta charset="utf-8">
<meta name="viewport" content="width=device-width, initial-scale=1">
<title>Approve access</title>
</head>
<body>
<main>
<h1>Approve access</h1>
{{if .Error}}<p role="alert">{{.Error}}</p>{{end}}
<p>An application calling itself <strong>{{.ClientName}}</strong> is requesting access to your account.</p>
<p>If you approve, access is sent to <strong>{{.RedirectHost}}</strong>.</p>
{{if .Scopes}}<p>It is asking for:</p>
<ul>{{range .Scopes}}<li>{{.}}</li>{{end}}</ul>{{end}}
{{if .Resources}}<p>For use at:</p>
<ul>{{range .Resources}}<li>{{.}}</li>{{end}}</ul>{{end}}
<form method="post" action="{{.Action}}">
<input type="hidden" name="` + FieldConsentToken + `" value="{{.CSRFToken}}">
<p><button type="submit" name="` + FieldConsentDecision + `" value="` + ConsentApprove + `">Approve</button>
<button type="submit" name="` + FieldConsentDecision + `" value="` + ConsentDeny + `">Deny</button></p>
</form>
</main>
</body>
</html>
`))

// renderDefaultConsent writes the shipped consent page.
func renderDefaultConsent(_ context.Context, res http.ResponseWriter, view *ConsentView) {
	res.Header().Set("Content-Type", "text/html; charset=utf-8")

	// A refused submission is answered 403 rather than 200, so that a client
	// driving this without a browser can tell the two renders apart.
	status := http.StatusOK
	if view.Error != "" {
		status = http.StatusForbidden
	}

	res.WriteHeader(status)

	//nolint:errcheck // the status and part of the body are already sent; see renderDefaultLogin.
	_ = consentTemplate.Execute(res, view)
}

// authorizeResolved answers a request whose resource owner a SubjectResolver
// has already identified.
//
// Knowing who the user is says nothing about whether they meant to give this
// client anything: a cookie is sent on any link the user follows, including one
// the client wrote. So unless the client is trusted, the user is asked, and
// only their approval issues a code.
func (s *Server) authorizeResolved(
	ctx context.Context,
	op observability.Operation,
	res http.ResponseWriter,
	req *http.Request,
	authorized *authorizeRequest,
	subject Subject,
) {
	asker := subject.Clone()

	trusted, err := s.clientTrust.Trusted(ctx, &asker, authorized.export())
	if err != nil {
		s.redirectError(res, req, authorized, s.fail(ctx, op, endpointAuthorize,
			newProtocolError(http.StatusInternalServerError, ErrorCodeServerError, "could not evaluate the client", err)))

		return
	}

	if trusted {
		s.issueCode(ctx, op, res, req, authorized, subject)

		return
	}

	// PostForm rather than Form throughout: the query string is the client's,
	// and a client must not be able to answer its own consent page.
	if req.Method != http.MethodPost ||
		(!req.PostForm.Has(FieldConsentToken) && !req.PostForm.Has(FieldConsentDecision)) {
		s.renderConsent(ctx, op, res, req, authorized, "")

		return
	}

	if !validConsentToken(req) {
		op.Logger().Info("refusing consent decision with a missing or mismatched token")
		s.renderConsent(ctx, op, res, req, authorized, consentUnverifiedMessage)

		return
	}

	switch req.PostForm.Get(FieldConsentDecision) {
	case ConsentApprove:
		s.issueCode(ctx, op, res, req, authorized, subject)
	case ConsentDeny:
		s.redirectError(res, req, authorized, s.fail(ctx, op, endpointAuthorize,
			newProtocolError(http.StatusForbidden, ErrorCodeAccessDenied, "the resource owner denied the request", nil)))
	default:
		s.renderConsent(ctx, op, res, req, authorized, consentUndecidedMessage)
	}
}

// renderConsent draws the consent page, with a fresh nonce in a cookie and in
// the view.
//
// The headers are set here rather than by the renderer so that a replacement
// renderer has them too: a consent page that can be framed is one a user can be
// tricked into clicking through.
func (s *Server) renderConsent(
	ctx context.Context,
	op observability.Operation,
	res http.ResponseWriter,
	req *http.Request,
	authorized *authorizeRequest,
	message string,
) {
	token, err := random.GenerateHexEncodedString(ctx, consentTokenByteLength)
	if err != nil {
		s.redirectError(res, req, authorized, s.fail(ctx, op, endpointAuthorize,
			newProtocolError(http.StatusInternalServerError, ErrorCodeServerError, "could not render the consent page",
				platformerrors.Wrap(err, "minting consent token"))))

		return
	}

	http.SetCookie(res, &http.Cookie{
		Name:  consentCookieName,
		Value: token,
		Path:  s.authorizeCookiePath(req),
		// Rounded up, because a Max-Age of zero is no Max-Age at all.
		MaxAge:   int((s.codeTTL + time.Second - 1) / time.Second),
		HttpOnly: true,
		Secure:   true,
		SameSite: http.SameSiteStrictMode,
	})

	header := res.Header()
	header.Set("Cache-Control", "no-store")
	header.Set("Pragma", "no-cache")
	header.Set("Content-Security-Policy", "frame-ancestors 'none'")
	header.Set("X-Frame-Options", "DENY")
	header.Set("Referrer-Policy", "no-referrer")

	s.consentRenderer.RenderConsent(ctx, res, &ConsentView{
		Action:       consentAction(req),
		Error:        message,
		CSRFToken:    token,
		ClientName:   displayName(authorized.client),
		RedirectHost: redirectDestination(authorized.redirectURI),
		Scopes:       slices.Clone(authorized.scopes),
		Resources:    slices.Clone(authorized.resources),
	})
}

// validConsentToken reports whether a consent POST carries the nonce its page
// was rendered with, in the cookie and in the form both.
func validConsentToken(req *http.Request) bool {
	cookie, err := req.Cookie(consentCookieName)
	if err != nil || cookie.Value == "" {
		return false
	}

	return equalHash(cookie.Value, req.PostForm.Get(FieldConsentToken))
}

// consentAction renders where the consent form posts: this same URL, with the
// authorization request that was validated in its query.
//
// The request is read from the query and the body together, so a request that
// arrived as a POST may have been validated against parameters its query does
// not hold. Carrying the query across as it stands would then show the user one
// request and have them approve another, so every protocol parameter is written
// from the values that were read.
//
// The reference is relative, a query and nothing else, so it posts to the path
// the browser is on even when a proxy or http.StripPrefix shortened the one
// this handler sees.
func consentAction(req *http.Request) string {
	query := req.URL.Query()

	for _, param := range []string{
		paramClientID, paramRedirectURI, paramResponseType, paramScope, paramState,
		paramResource, paramCodeChallenge, paramCodeChallengeMethod,
	} {
		if values, ok := req.Form[param]; ok {
			query[param] = values
		}
	}

	return "?" + query.Encode()
}

// authorizeCookiePath is the path the browser knows this endpoint by, which is
// what the consent cookie is limited to.
//
// Usually that is the advertised endpoint, and under an issuer with a path it
// differs from the request's when something in front of this handler stripped
// the prefix. A request path the advertised one does not end in means a
// deployment mounted the handler somewhere else, and there the request is right.
func (s *Server) authorizeCookiePath(req *http.Request) string {
	advertised := PathAuthorize

	_, rest, _ := strings.Cut(s.issuer, "://")
	if i := strings.IndexByte(rest, '/'); i >= 0 {
		advertised = rest[i:] + PathAuthorize
	}

	if requested := req.URL.EscapedPath(); !strings.HasSuffix(advertised, requested) {
		return requested
	}

	return advertised
}

// redirectDestination renders where a code would be sent, for a human.
//
// The host, for a web address. A private-use scheme such as
// com.example.app:/callback names an application rather than a host, so the
// whole URI is shown.
func redirectDestination(redirectURI string) string {
	parsed, err := url.Parse(redirectURI)
	if err != nil || parsed.Host == "" || (parsed.Scheme != schemeHTTPS && parsed.Scheme != schemeHTTP) {
		return redirectURI
	}

	return parsed.Host
}
