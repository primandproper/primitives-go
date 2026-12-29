package routing

import (
	"github.com/primandproper/primitives-go/v3/encoding"
)

type (
	// Option customizes a single route's registration and its generated OpenAPI
	// operation.
	Option func(*routeConfig)

	additionalResponse struct {
		body        any
		description string
		status      int
	}

	// routeConfig is the resolved per-route configuration.
	routeConfig struct {
		contentType         encoding.ContentType
		operationID         string
		summary             string
		description         string
		requestContentType  string
		tags                []string
		additionalResponses []additionalResponse
		middleware          []Middleware
		maxRequestBody      int64
		successStatus       int
		deprecated          bool
		envelope            bool
	}
)

// DefaultMaxRequestBody is the request-body bound every route gets when neither
// it nor its Router sets one: decoded, raw, and Handle routes alike. Routes that
// carry larger documents say so with WithMaxRequestBody or Router.MaxRequestBody.
const DefaultMaxRequestBody int64 = 1 << 20 // 1 MiB

// newRouteConfig builds the default per-route config for a method, inheriting the
// Router's default tags, envelope setting, and request-body bound.
func newRouteConfig(method string, r *Router) *routeConfig {
	return &routeConfig{
		tags:           append([]string(nil), r.tags...),
		successStatus:  defaultSuccessStatus(method),
		envelope:       r.envelopeDefault,
		maxRequestBody: r.maxRequestBody,
	}
}

// WithSummary sets the operation's short summary.
func WithSummary(summary string) Option {
	return func(rc *routeConfig) { rc.summary = summary }
}

// WithDescription sets the operation's long description.
func WithDescription(description string) Option {
	return func(rc *routeConfig) { rc.description = description }
}

// WithOperationID overrides the generated operation ID.
func WithOperationID(id string) Option {
	return func(rc *routeConfig) { rc.operationID = id }
}

// WithTags adds OpenAPI tags to the operation (in addition to any Router defaults).
func WithTags(tags ...string) Option {
	return func(rc *routeConfig) { rc.tags = append(rc.tags, tags...) }
}

// WithDeprecated marks the operation as deprecated.
func WithDeprecated() Option {
	return func(rc *routeConfig) { rc.deprecated = true }
}

// WithResponseStatus overrides the success HTTP status (default 200, or 201 for POST).
func WithResponseStatus(status int) Option {
	return func(rc *routeConfig) { rc.successStatus = status }
}

// WithContentType overrides the response content type for this route.
//
// It does not change what the route accepts: request bodies are decoded by the
// Router's encoder, which takes only its own content type and those added with
// encoding.WithAcceptedContentTypes.
func WithContentType(contentType encoding.ContentType) Option {
	return func(rc *routeConfig) { rc.contentType = contentType }
}

// WithRequestContentType sets the media type the route's request body is
// documented under.
//
// It is documentation only: nothing checks an incoming request against it. A
// decoded body still has to arrive as a content type the Router's encoder
// accepts, and anything else is a 415, so on such a route name one of those. A
// RawBody route accepts any, and is the one that wants this option: a GeoJSON
// document arrives as "application/geo+json", and a spec that calls it
// "application/json" sends every generated client the wrong Content-Type header.
//
// Unset, a decoded body is documented as the content type of the Router's encoder
// and a raw one as application/octet-stream, which is what an unparsed body with
// no declared media type is. The encoder's type is read from a ContentType()
// encoding.ContentType method, which *encoding.EncoderDecoder has. An encoder
// without one, such as a wrapper that does not forward it, is documented as
// application/json.
func WithRequestContentType(contentType string) Option {
	return func(rc *routeConfig) { rc.requestContentType = contentType }
}

// WithMaxRequestBody bounds this route's request body, in bytes, overriding any
// Router-wide default from WithDefaultMaxRequestBody.
//
// The bound applies to whichever body the route has, decoded or raw. A request
// over it is answered 413 without the handler running, and the connection is not
// left reading a body that has already been refused.
//
// It is per-route because the alternative is one number for every endpoint a
// service has, which has to be the largest one any endpoint needs: the route
// that accepts a 10 MiB import sets the ceiling that the login route then also
// runs under.
//
// A value of zero or less is no bound, which is how a route opts out of
// DefaultMaxRequestBody.
func WithMaxRequestBody(n int64) Option {
	return func(rc *routeConfig) { rc.maxRequestBody = n }
}

// WithEnvelope toggles wrapping the response body in errors/http.APIResponse[Out].
// Enveloping is on by default (configurable at the Router level).
func WithEnvelope(enabled bool) Option {
	return func(rc *routeConfig) { rc.envelope = enabled }
}

// WithAdditionalResponse documents an additional response (e.g. a 404 with an error body).
func WithAdditionalResponse(status int, body any, description string) Option {
	return func(rc *routeConfig) {
		rc.additionalResponses = append(rc.additionalResponses, additionalResponse{
			status:      status,
			body:        body,
			description: description,
		})
	}
}

// WithMiddleware applies middleware to this route only.
func WithMiddleware(middleware ...Middleware) Option {
	return func(rc *routeConfig) { rc.middleware = append(rc.middleware, middleware...) }
}
