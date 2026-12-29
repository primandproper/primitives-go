package routing

import (
	"net/http"
	"strconv"
	"time"
)

// Values for SecurityHeaders.FrameOptions.
const (
	// FrameOptionsDeny refuses every page that would frame a response.
	FrameOptionsDeny = "DENY"
	// FrameOptionsSameOrigin lets only pages of the same origin frame a response.
	FrameOptionsSameOrigin = "SAMEORIGIN"
)

// SecurityHeaders are the browser protections a backend sets on every response
// when it is given them. The zero value sets only
// "X-Content-Type-Options: nosniff", which is always sent.
//
// The headers are set before the handler runs, so a route that needs a different
// value sets its own.
type SecurityHeaders struct {
	// FrameOptions is the X-Frame-Options value. Empty sends no header.
	FrameOptions string
	// HSTSMaxAge is how long a browser that has seen the response over HTTPS
	// refuses to use plain HTTP for the host, in whole seconds. Less than a
	// second sends no Strict-Transport-Security header. A browser remembers the
	// value, so it cannot be taken back by removing the header.
	HSTSMaxAge time.Duration
	// HSTSIncludeSubdomains extends HSTSMaxAge to every subdomain of the host.
	HSTSIncludeSubdomains bool
}

// Middleware returns the middleware that sets the headers.
func (h SecurityHeaders) Middleware() Middleware {
	var hsts string
	if seconds := int64(h.HSTSMaxAge / time.Second); seconds > 0 {
		hsts = "max-age=" + strconv.FormatInt(seconds, 10)
		if h.HSTSIncludeSubdomains {
			hsts += "; includeSubDomains"
		}
	}

	return func(next http.Handler) http.Handler {
		return http.HandlerFunc(func(res http.ResponseWriter, req *http.Request) {
			header := res.Header()
			header.Set("X-Content-Type-Options", "nosniff")

			if h.FrameOptions != "" {
				header.Set("X-Frame-Options", h.FrameOptions)
			}

			if hsts != "" {
				header.Set("Strict-Transport-Security", hsts)
			}

			next.ServeHTTP(res, req)
		})
	}
}
