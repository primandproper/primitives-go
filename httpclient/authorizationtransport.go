package httpclient

import (
	"context"
	"net/http"

	platformerrors "github.com/primandproper/primitives-go/v3/errors"
)

// authorizationTransport sets a request's Authorization header from a hook,
// above the response cache so the cache can see it.
type authorizationTransport struct {
	base       http.RoundTripper
	credential func(context.Context) (string, error)
	obs        *transportObserver
}

var _ http.RoundTripper = (*authorizationTransport)(nil)

// RoundTrip attaches the credential and sends the request.
func (t *authorizationTransport) RoundTrip(req *http.Request) (*http.Response, error) {
	if req.Header.Get("Authorization") != "" || redirectedAcrossOrigins(req) {
		return t.base.RoundTrip(req)
	}

	credential, err := t.credential(req.Context())
	if err != nil {
		closeRequestBody(req)

		t.obs.o11y.Logger().WithRequest(req).Error("resolving the outbound request's credential", err)

		return nil, platformerrors.Wrap(err, "resolving the request's credential")
	}

	if credential == "" {
		return t.base.RoundTrip(req)
	}

	// RoundTrip must not modify the request it is given, and Clone gives the
	// copy a header map of its own.
	authorized := req.Clone(req.Context())
	if authorized.Header == nil {
		authorized.Header = http.Header{}
	}

	authorized.Header.Set("Authorization", credential)

	return t.base.RoundTrip(authorized)
}

// closeRequestBody closes the body of a request a transport is refusing to send.
// A RoundTripper owns the body it was given, on the error path too, and
// http.Client leaves closing it to the transport.
func closeRequestBody(req *http.Request) {
	if req.Body != nil {
		_ = req.Body.Close() //nolint:errcheck // the request is already failing for a better reason
	}
}

// redirectedAcrossOrigins reports whether req is http.Client following a
// redirect in a chain that touched any other origin.
//
// http.Client drops an Authorization header the caller set when a redirect
// leaves the host, but it follows redirects above the transport, so it cannot
// drop one this layer is about to add. Without this check the credential would
// go to whatever host a redirect named. A hop whose request is unknown counts
// as another origin, since nothing shows that it was not.
func redirectedAcrossOrigins(req *http.Request) bool {
	for resp := req.Response; resp != nil; resp = resp.Request.Response {
		if resp.Request == nil || !sameOrigin(resp.Request.URL, req.URL) {
			return true
		}
	}

	return false
}
