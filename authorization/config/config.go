package authorizationcfg

import (
	"context"
	"time"

	"github.com/primandproper/primitives-go/v3/authorization"
	"github.com/primandproper/primitives-go/v3/authorization/cached"
	"github.com/primandproper/primitives-go/v3/authorization/static"
	"github.com/primandproper/primitives-go/v3/cache"
	"github.com/primandproper/primitives-go/v3/config"
	"github.com/primandproper/primitives-go/v3/config/cfgnorm"
	"github.com/primandproper/primitives-go/v3/errors"
	"github.com/primandproper/primitives-go/v3/observability"
	"github.com/primandproper/primitives-go/v3/observability/logging"
	"github.com/primandproper/primitives-go/v3/observability/metrics"
	"github.com/primandproper/primitives-go/v3/observability/tracing"

	validation "github.com/go-ozzo/ozzo-validation/v4"
)

// ProviderStatic names the resolver this package builds, and is the only
// provider it implements. A deployment resolving policy from SQL is configured
// by platform-go's rbac/config, which embeds this Config and selects between
// those tables and this resolver.
//
// An unset Provider selects it, which is what keeps the zero Config valid.
const ProviderStatic = "static"

// Config configures a policy resolver.
//
// The zero value is valid and yields a working static resolver that grants
// nothing.
type Config struct {

	// Provider selects the implementation. ProviderStatic is the only value
	// this package builds, and an unset Provider takes it — so the zero Config
	// stays valid, as this type documents above.
	//
	// It is declared here rather than only on the domain half so that the
	// variable is read by somebody — see NewPolicyResolver for what that buys,
	// why the refusal is not a validation rule, and why NewCachedResolver
	// makes none.
	Provider string `env:"PROVIDER" json:"provider,omitempty" yaml:"provider,omitempty"`
	// Roles is the policy for the static resolver. It is loadable from JSON or
	// YAML, so a static deployment can change policy by shipping config rather
	// than code.
	Roles []authorization.Role `json:"roles,omitempty" yaml:"roles,omitempty"`
	// CacheTTL sets how long a resolution is cached when a cache is supplied to
	// NewPolicyResolver. Zero uses the cached package's default.
	CacheTTL config.Duration `env:"CACHE_TTL" json:"cacheTTL,omitempty" yaml:"cacheTTL,omitempty"`
}

var _ validation.ValidatableWithContext = (*Config)(nil)

// ValidateWithContext validates a Config.
func (cfg *Config) ValidateWithContext(ctx context.Context) error {
	return validation.ValidateStructWithContext(ctx, cfg,
		// cached.WithTTL folds anything that is not positive into "leave the
		// default", so without this rule a negative TTL is a deployment asking
		// for something it silently does not get. Zero still means the default,
		// which is what an unset field is.
		validation.Field(&cfg.CacheTTL, validation.Min(time.Duration(0))),
	)
}

// Option configures how NewPolicyResolver assembles its resolver.
//
// The backend options are passthroughs, each applying only when the backend it
// names is built, so one wiring site can carry options for whichever shape a
// given deployment turns out to run. They are appended after the options this
// package derives from its arguments, so a caller can override what it would
// otherwise be given.
type Option func(*options)

// options collects the passthrough options for each backend, plus the
// observability the resolver is built with.
type options struct {
	logger          logging.Logger
	tracerProvider  tracing.Provider
	metricsProvider metrics.Provider

	static []static.Option
	cached []cached.Option
}

// newOptions applies opts, ignoring nil entries.
func newOptions(opts []Option) *options {
	o := &options{}
	for _, opt := range opts {
		if opt != nil {
			opt(o)
		}
	}

	return o
}

// WithStaticOptions passes opts to the static resolver.
func WithStaticOptions(opts ...static.Option) Option {
	return func(o *options) { o.static = append(o.static, opts...) }
}

// WithCachedOptions passes opts to the caching decorator, which is applied only
// when a cache is supplied.
func WithCachedOptions(opts ...cached.Option) Option {
	return func(o *options) { o.cached = append(o.cached, opts...) }
}

// WithLogger attaches a logger. An absent logger logs nowhere.
func WithLogger(logger logging.Logger) Option {
	return func(o *options) { o.logger = logger }
}

// WithTracerProvider attaches a tracer provider, enabling spans on policy
// resolution. An absent tracer provider traces nowhere.
func WithTracerProvider(tracerProvider tracing.Provider) Option {
	return func(o *options) { o.tracerProvider = tracerProvider }
}

// WithMetricsProvider attaches a metrics provider. An absent provider records
// nothing.
func WithMetricsProvider(metricsProvider metrics.Provider) Option {
	return func(o *options) { o.metricsProvider = metricsProvider }
}

// WithPillars attaches a logger, tracer provider, and metrics provider in one
// go, for the common case where a caller has already built them together. A nil
// Pillars attaches nothing.
//
// It is applied in order with the individual options, so a caller can hand over
// its pillars and then override one of them.
func WithPillars(p *observability.Pillars) Option {
	return func(o *options) { o.logger, o.tracerProvider, o.metricsProvider = p.Deps() }
}

// NewPolicyResolver builds the static resolver from cfg, wrapped in
// authorization/cached when c is non-nil.
//
// c is optional. When it is nil the resolver answers from its own declarations
// every time, which for the static resolver is a map lookup.
//
// The result is an interface, so a caller that needs to drop cached policy
// after an edit type-asserts authorization.PolicyInvalidator rather than a
// concrete type — whether a cache is in the chain is this function's decision,
// not the caller's.
//
// A deployment resolving policy from SQL calls authzdbcfg.NewPolicyResolver
// instead; it selects between that store and this resolver, and delegates here
// for the half it does not own.
func NewPolicyResolver(
	ctx context.Context,
	cfg *Config,
	c cache.Cache[authorization.PermissionSet],
	opts ...Option,
) (authorization.PolicyResolver, error) {
	// A nil config is the zero config, which this package documents as valid.
	// It is still put through validation below, so the two spellings of
	// "unconfigured" cannot diverge.
	if cfg == nil {
		cfg = &Config{}
	}

	// The refusal lives here and deliberately in three places it does not: not
	// in ValidateWithContext, not in NewCachedResolver, and not on the zero
	// Config. rbac/config embeds this one with no env tag, so one PROVIDER
	// populates both Provider fields; a validation rule would fail every SQL
	// deployment before its dispatch ran, and NewCachedResolver is called by
	// that dispatch's database branch with this very Config. An empty Provider
	// is ProviderStatic, which is what the zero value's promise rests on.
	if p := cfgnorm.Provider(cfg.Provider); p != "" && p != ProviderStatic {
		return nil, errors.Wrapf(errors.ErrUnknownProvider,
			"authorization provider %q: this config builds the static resolver only, "+
				"and a SQL-backed one is built by platform-go's rbac/config", cfg.Provider)
	}

	if err := cfg.ValidateWithContext(ctx); err != nil {
		return nil, errors.Wrap(err, "validating authorization config")
	}

	o := newOptions(opts)

	// Built into a variable and returned only once err is known to be nil:
	// static.NewResolver returns a *static.Resolver, and returning it straight
	// through would hand back a non-nil PolicyResolver wrapping a nil pointer
	// whenever it failed.
	resolver, err := static.NewResolver(cfg.Roles, append([]static.Option{
		static.WithLogger(o.logger),
	}, o.static...)...)
	if err != nil {
		return nil, err
	}

	return NewCachedResolver(ctx, cfg, resolver, c, opts...)
}

// NewCachedResolver wraps resolver in authorization/cached when c is non-nil,
// and hands it back untouched when c is nil. A nil resolver is
// errors.ErrNilInputParameter either way.
//
// It is exported for authzdbcfg, which builds the SQL-backed resolver this
// package cannot and then needs the same wrapping applied to it. Keeping the
// CacheTTL read and the cached.NewResolver call in one place is the point: a
// second copy on the database branch could drift from this one, and nothing
// would say so.
//
// It takes a context so the config it is handed goes through the same
// ValidateWithContext its sibling runs. It was the one config constructor here
// that took none, and so the one that could not validate: an out-of-range
// CacheTTL reached cached.NewResolver from this door and was refused at the
// other, which is a config that loads or does not depending on which
// constructor a wiring site happened to call.
func NewCachedResolver(
	ctx context.Context,
	cfg *Config,
	resolver authorization.PolicyResolver,
	c cache.Cache[authorization.PermissionSet],
	opts ...Option,
) (authorization.PolicyResolver, error) {
	if cfg == nil {
		cfg = &Config{}
	}

	if err := cfg.ValidateWithContext(ctx); err != nil {
		return nil, errors.Wrap(err, "validating authorization config")
	}

	if resolver == nil {
		return nil, errors.Wrap(errors.ErrNilInputParameter, "policy resolver")
	}

	if c == nil {
		return resolver, nil
	}

	o := newOptions(opts)

	// Built into a variable and returned only once err is known to be nil, for
	// the reason NewPolicyResolver gives above.
	cachedResolver, err := cached.NewResolver(resolver, c, append([]cached.Option{
		cached.WithLogger(o.logger),
		cached.WithTracerProvider(o.tracerProvider),
		cached.WithMetricsProvider(o.metricsProvider),
		cached.WithTTL(cfg.CacheTTL.Duration()),
	}, o.cached...)...)
	if err != nil {
		return nil, err
	}

	return cachedResolver, nil
}
