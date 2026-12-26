// Package routingcfg selects and builds a routing backend from configuration:
// chi, net/http's ServeMux, httprouter, or gin.
//
// Every backend requires a service name, and those rules are enforced from here
// rather than left to the backend: a router built from a config that named only
// a provider used to run with an empty service name on all of its spans, which
// is the kind of thing nobody notices until they go looking for the traces.
package routingcfg

import (
	"context"
	"slices"
	"time"

	"github.com/primandproper/primitives-go/v3/config"
	"github.com/primandproper/primitives-go/v3/config/cfgnorm"
	"github.com/primandproper/primitives-go/v3/encoding"
	"github.com/primandproper/primitives-go/v3/errors"
	"github.com/primandproper/primitives-go/v3/routing"
	"github.com/primandproper/primitives-go/v3/routing/backends/chi"
	"github.com/primandproper/primitives-go/v3/routing/backends/gin"
	"github.com/primandproper/primitives-go/v3/routing/backends/httprouter"
	"github.com/primandproper/primitives-go/v3/routing/backends/stdlib"

	validation "github.com/go-ozzo/ozzo-validation/v4"
)

const (
	// ProviderChi is the string we use to refer to chi.
	ProviderChi = "chi"
	// ProviderStdlib is the string we use to refer to the net/http.ServeMux backend.
	ProviderStdlib = "stdlib"
	// ProviderHTTPRouter is the string we use to refer to the julienschmidt/httprouter backend.
	ProviderHTTPRouter = "httprouter"
	// ProviderGin is the string we use to refer to the gin-gonic/gin backend.
	ProviderGin = "gin"
)

// DefaultHSTSMaxAge is the HSTS lifetime when security headers are enabled and
// none is configured.
const DefaultHSTSMaxAge = 365 * 24 * time.Hour

// Config configures our router.
type Config struct {
	_ struct{} `json:"-" yaml:"-"`

	// MaxRequestBody bounds, in bytes, the request body of every route that does
	// not set its own bound. Nil means routing.DefaultMaxRequestBody, and zero
	// means no bound.
	MaxRequestBody *int64 `env:"MAX_REQUEST_BODY" json:"maxRequestBody,omitempty" yaml:"maxRequestBody,omitempty"`

	// RequestTimeout is how long a request may run before its context is
	// cancelled, on every route without a routing.RequestTimeout of its own. Nil
	// means routing.DefaultRequestTimeout, and zero means no timeout. The
	// server's write timeout is separate, and has to be longer than this.
	RequestTimeout *config.Duration `env:"REQUEST_TIMEOUT" json:"requestTimeout,omitempty" yaml:"requestTimeout,omitempty"`

	Chi        *chi.Config        `env:",init"    envPrefix:"CHI_"          json:"chiConfig,omitempty"        yaml:"chiConfig,omitempty"`
	Stdlib     *stdlib.Config     `env:",init"    envPrefix:"STDLIB_"       json:"stdlibConfig,omitempty"     yaml:"stdlibConfig,omitempty"`
	HTTPRouter *httprouter.Config `env:",init"    envPrefix:"HTTPROUTER_"   json:"httpRouterConfig,omitempty" yaml:"httpRouterConfig,omitempty"`
	Gin        *gin.Config        `env:",init"    envPrefix:"GIN_"          json:"ginConfig,omitempty"        yaml:"ginConfig,omitempty"`
	Provider   string             `env:"PROVIDER" json:"provider,omitempty" yaml:"provider,omitempty"`

	// SecurityHeaders sets browser protections on every response. Off by default.
	SecurityHeaders SecurityHeadersConfig `envPrefix:"SECURITY_HEADERS_" json:"securityHeaders,omitzero" yaml:"securityHeaders,omitempty"`

	// TrustedProxyHops is how many proxies in front of the server append to
	// X-Forwarded-For. 0, the default, ignores forwarding headers. See the
	// routing package's docs for choosing a value.
	TrustedProxyHops int `env:"TRUSTED_PROXY_HOPS" json:"trustedProxyHops,omitempty" yaml:"trustedProxyHops,omitempty"`
}

// SecurityHeadersConfig configures the response headers that tell a browser to
// restrict what it does with a response.
type SecurityHeadersConfig struct {
	_ struct{} `json:"-" yaml:"-"`

	// HSTSMaxAge is how long a browser refuses plain HTTP for the host after
	// seeing it over HTTPS. Nil means DefaultHSTSMaxAge, and zero sends no
	// Strict-Transport-Security header.
	HSTSMaxAge *config.Duration `env:"HSTS_MAX_AGE" json:"hstsMaxAge,omitempty" yaml:"hstsMaxAge,omitempty"`

	// FrameOptions is DENY or SAMEORIGIN. Empty means DENY.
	FrameOptions string `env:"FRAME_OPTIONS" json:"frameOptions,omitempty" yaml:"frameOptions,omitempty"`

	// HSTSIncludeSubdomains extends HSTS to every subdomain of the host, all of
	// which then have to serve HTTPS.
	HSTSIncludeSubdomains bool `env:"HSTS_INCLUDE_SUBDOMAINS" json:"hstsIncludeSubdomains,omitempty" yaml:"hstsIncludeSubdomains,omitempty"`

	// Enabled turns the headers on. The other fields do nothing without it.
	Enabled bool `env:"ENABLED" json:"enabled,omitempty" yaml:"enabled,omitempty"`
}

var _ validation.ValidatableWithContext = (*SecurityHeadersConfig)(nil)

// WithDefaults returns a copy of cfg with every unset field given its default.
func (cfg SecurityHeadersConfig) WithDefaults() SecurityHeadersConfig {
	if cfg.HSTSMaxAge == nil {
		cfg.HSTSMaxAge = new(config.Duration(DefaultHSTSMaxAge))
	}

	if cfg.FrameOptions == "" {
		cfg.FrameOptions = routing.FrameOptionsDeny
	}

	return cfg
}

// ValidateWithContext validates cfg with its defaults applied.
func (cfg *SecurityHeadersConfig) ValidateWithContext(ctx context.Context) error {
	resolved := cfg.WithDefaults()

	return validation.ValidateStructWithContext(ctx, &resolved,
		validation.Field(&resolved.HSTSMaxAge, validation.Min(time.Duration(0))),
		validation.Field(&resolved.FrameOptions, validation.In(routing.FrameOptionsDeny, routing.FrameOptionsSameOrigin)),
	)
}

// headers is what cfg asks for, once defaulted.
func (cfg *SecurityHeadersConfig) headers() routing.SecurityHeaders {
	return routing.SecurityHeaders{
		FrameOptions:          cfg.FrameOptions,
		HSTSMaxAge:            cfg.HSTSMaxAge.Duration(),
		HSTSIncludeSubdomains: cfg.HSTSIncludeSubdomains,
	}
}

// providers are every backend this package implements. Validation and NewBackend
// both read it.
var providers = []string{ProviderChi, ProviderStdlib, ProviderHTTPRouter, ProviderGin}

var _ validation.ValidatableWithContext = (*Config)(nil)

// WithDefaults returns a copy of cfg with every unset field given its default.
func (cfg Config) WithDefaults() Config {
	if cfg.MaxRequestBody == nil {
		cfg.MaxRequestBody = new(routing.DefaultMaxRequestBody)
	}

	if cfg.RequestTimeout == nil {
		cfg.RequestTimeout = new(config.Duration(routing.DefaultRequestTimeout))
	}

	cfg.SecurityHeaders = cfg.SecurityHeaders.WithDefaults()

	return cfg
}

// ValidateWithContext validates a router config struct with its defaults applied.
//
// Provider is Required as well as constrained: ozzo's In skips empty values, so
// without it an unset provider validated cleanly and then matched no dispatch
// case.
//
// The selected backend's own config is required and validated, and the others
// are skipped. Every backend requires a ServiceName and every one of those
// rules was unreachable, because nothing named the sub-config fields here and
// nothing called this from NewBackend — a router built from a config that named
// only a provider ran with an empty service name on all of its spans. The
// unselected backends are skipped rather than merely unguarded because ozzo
// validates any non-nil pointer to a Validatable once a field's rules have run,
// and `env:",init"` leaves all four non-nil.
func (cfg *Config) ValidateWithContext(ctx context.Context) error {
	resolved := cfg.WithDefaults()
	provider := cfgnorm.Provider(resolved.Provider)

	return validation.ValidateStructWithContext(ctx, &resolved,
		validation.Field(&resolved.Provider, validation.Required, validation.By(func(any) error {
			// Checked normalized, matching dispatch. Dispatch itself compared
			// the raw string, so "Chi" reached neither.
			if !slices.Contains(providers, provider) {
				return errors.Wrapf(errors.ErrUnknownProvider, "routing provider %q", resolved.Provider)
			}

			return nil
		})),
		validation.Field(&resolved.TrustedProxyHops, validation.Min(0)),
		validation.Field(&resolved.MaxRequestBody, validation.Min(int64(0))),
		validation.Field(&resolved.RequestTimeout, validation.Min(time.Duration(0))),
		validation.Field(&resolved.SecurityHeaders, validation.By(func(any) error { return resolved.SecurityHeaders.ValidateWithContext(ctx) })),
		validation.Field(&resolved.Chi, validation.Skip.When(provider != ProviderChi), validation.Required),
		validation.Field(&resolved.Stdlib, validation.Skip.When(provider != ProviderStdlib), validation.Required),
		validation.Field(&resolved.HTTPRouter, validation.Skip.When(provider != ProviderHTTPRouter), validation.Required),
		validation.Field(&resolved.Gin, validation.Skip.When(provider != ProviderGin), validation.Required),
	)
}

// NewBackend provides a routing.Backend from a routing config, selecting the
// underlying router library by provider.
func NewBackend(ctx context.Context, cfg *Config, opts ...Option) (routing.Backend, error) {
	o := newOptions(opts)
	logger, tracerProvider, metricProvider := o.logger, o.tracerProvider, o.metricsProvider

	if cfg == nil {
		return nil, errors.ErrNilInputParameter
	}

	resolved := cfg.WithDefaults()

	provider, err := cfgnorm.SelectProvider(resolved.Provider, providers, "routing provider")
	if err != nil {
		return nil, err
	}

	if err = cfg.ValidateWithContext(ctx); err != nil {
		return nil, errors.Wrap(err, "validating routing config")
	}

	requestTimeout := resolved.RequestTimeout.Duration()

	switch provider {
	case ProviderChi:
		backendOpts := []chi.Option{
			chi.WithLogger(logger),
			chi.WithTracerProvider(tracerProvider),
			chi.WithMetricsProvider(metricProvider),
			chi.WithTrustedProxyHops(resolved.TrustedProxyHops),
			chi.WithRequestTimeout(requestTimeout),
		}
		if resolved.SecurityHeaders.Enabled {
			backendOpts = append(backendOpts, chi.WithSecurityHeaders(resolved.SecurityHeaders.headers()))
		}

		return chi.NewBackend(resolved.Chi, backendOpts...), nil
	case ProviderStdlib:
		backendOpts := []stdlib.Option{
			stdlib.WithLogger(logger),
			stdlib.WithTracerProvider(tracerProvider),
			stdlib.WithMetricsProvider(metricProvider),
			stdlib.WithTrustedProxyHops(resolved.TrustedProxyHops),
			stdlib.WithRequestTimeout(requestTimeout),
		}
		if resolved.SecurityHeaders.Enabled {
			backendOpts = append(backendOpts, stdlib.WithSecurityHeaders(resolved.SecurityHeaders.headers()))
		}

		return stdlib.NewBackend(resolved.Stdlib, backendOpts...), nil
	case ProviderHTTPRouter:
		backendOpts := []httprouter.Option{
			httprouter.WithLogger(logger),
			httprouter.WithTracerProvider(tracerProvider),
			httprouter.WithMetricsProvider(metricProvider),
			httprouter.WithTrustedProxyHops(resolved.TrustedProxyHops),
			httprouter.WithRequestTimeout(requestTimeout),
		}
		if resolved.SecurityHeaders.Enabled {
			backendOpts = append(backendOpts, httprouter.WithSecurityHeaders(resolved.SecurityHeaders.headers()))
		}

		return httprouter.NewBackend(resolved.HTTPRouter, backendOpts...), nil
	case ProviderGin:
		backendOpts := []gin.Option{
			gin.WithLogger(logger),
			gin.WithTracerProvider(tracerProvider),
			gin.WithMetricsProvider(metricProvider),
			gin.WithTrustedProxyHops(resolved.TrustedProxyHops),
			gin.WithRequestTimeout(requestTimeout),
		}
		if resolved.SecurityHeaders.Enabled {
			backendOpts = append(backendOpts, gin.WithSecurityHeaders(resolved.SecurityHeaders.headers()))
		}

		return gin.NewBackend(resolved.Gin, backendOpts...), nil
	default:
		return nil, errors.Wrapf(errors.ErrUnknownProvider, "routing provider %q", resolved.Provider)
	}
}

// NewRouter provides a fully-wired *routing.Router from a routing config: it
// selects the backend by provider and layers the declarative Router on top,
// bounding request bodies at cfg.MaxRequestBody.
func NewRouter(
	ctx context.Context,
	cfg *Config,
	enc encoding.ServerEncoderDecoder,
	opts ...Option,
) (*routing.Router, error) {
	o := newOptions(opts)

	backend, err := NewBackend(ctx, cfg, opts...)
	if err != nil {
		return nil, err
	}

	resolved := cfg.WithDefaults()

	routerOpts := append([]routing.RouterOption{
		routing.WithLogger(o.logger),
		routing.WithTracerProvider(o.tracerProvider),
		routing.WithDefaultMaxRequestBody(*resolved.MaxRequestBody),
	}, o.router...)

	return routing.New(backend, enc, routerOpts...), nil
}
