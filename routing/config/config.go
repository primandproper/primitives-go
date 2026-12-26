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

// Config configures our router.
type Config struct {
	_ struct{} `json:"-" yaml:"-"`

	// MaxRequestBody bounds, in bytes, the request body of every route that does
	// not set its own bound. Nil means routing.DefaultMaxRequestBody, and zero
	// means no bound.
	MaxRequestBody *int64 `env:"MAX_REQUEST_BODY" json:"maxRequestBody,omitempty" yaml:"maxRequestBody,omitempty"`

	Chi        *chi.Config        `env:",init"    envPrefix:"CHI_"          json:"chiConfig,omitempty"        yaml:"chiConfig,omitempty"`
	Stdlib     *stdlib.Config     `env:",init"    envPrefix:"STDLIB_"       json:"stdlibConfig,omitempty"     yaml:"stdlibConfig,omitempty"`
	HTTPRouter *httprouter.Config `env:",init"    envPrefix:"HTTPROUTER_"   json:"httpRouterConfig,omitempty" yaml:"httpRouterConfig,omitempty"`
	Gin        *gin.Config        `env:",init"    envPrefix:"GIN_"          json:"ginConfig,omitempty"        yaml:"ginConfig,omitempty"`
	Provider   string             `env:"PROVIDER" json:"provider,omitempty" yaml:"provider,omitempty"`

	// TrustedProxyHops is how many proxies in front of the server append to
	// X-Forwarded-For. 0, the default, ignores forwarding headers. See the
	// routing package's docs for choosing a value.
	TrustedProxyHops int `env:"TRUSTED_PROXY_HOPS" json:"trustedProxyHops,omitempty" yaml:"trustedProxyHops,omitempty"`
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

	switch provider {
	case ProviderChi:
		return chi.NewBackend(resolved.Chi, chi.WithLogger(logger), chi.WithTracerProvider(tracerProvider), chi.WithMetricsProvider(metricProvider), chi.WithTrustedProxyHops(resolved.TrustedProxyHops)), nil
	case ProviderStdlib:
		return stdlib.NewBackend(resolved.Stdlib, stdlib.WithLogger(logger), stdlib.WithTracerProvider(tracerProvider), stdlib.WithMetricsProvider(metricProvider), stdlib.WithTrustedProxyHops(resolved.TrustedProxyHops)), nil
	case ProviderHTTPRouter:
		return httprouter.NewBackend(resolved.HTTPRouter, httprouter.WithLogger(logger), httprouter.WithTracerProvider(tracerProvider), httprouter.WithMetricsProvider(metricProvider), httprouter.WithTrustedProxyHops(resolved.TrustedProxyHops)), nil
	case ProviderGin:
		return gin.NewBackend(resolved.Gin, gin.WithLogger(logger), gin.WithTracerProvider(tracerProvider), gin.WithMetricsProvider(metricProvider), gin.WithTrustedProxyHops(resolved.TrustedProxyHops)), nil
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
