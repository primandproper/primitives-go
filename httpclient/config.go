package httpclient

import (
	"context"
	"time"

	"github.com/primandproper/primitives-go/v3/config"

	validation "github.com/go-ozzo/ozzo-validation/v4"
)

const (
	defaultTimeout             = 10 * time.Second
	defaultMaxIdleConns        = 100
	defaultMaxIdleConnsPerHost = 100
)

// Config configures an HTTP client.
//
// DisableRedirects is stated in the negative so that the zero Config says nothing
// about redirects and leaves the client its default, which is to follow them
// unless it signs or authorizes its requests. Having a client that does either
// follow them takes WithFollowRedirects(true) in code; false here is not that.
type Config struct {
	Timeout             config.Duration `env:"TIMEOUT"                 json:"timeout,omitempty"             yaml:"timeout,omitempty"`
	MaxIdleConns        int             `env:"MAX_IDLE_CONNS"          json:"maxIdleConns,omitempty"        yaml:"maxIdleConns,omitempty"`
	MaxIdleConnsPerHost int             `env:"MAX_IDLE_CONNS_PER_HOST" json:"maxIdleConnsPerHost,omitempty" yaml:"maxIdleConnsPerHost,omitempty"`
	EnableTracing       bool            `env:"ENABLE_TRACING"          json:"enableTracing,omitempty"       yaml:"enableTracing,omitempty"`
	DisableRedirects    bool            `env:"DISABLE_REDIRECTS"       json:"disableRedirects,omitempty"    yaml:"disableRedirects,omitempty"`
}

var _ validation.ValidatableWithContext = (*Config)(nil)

// WithDefaults returns a copy of cfg with every unset field given its default:
// the same defaults a client built from no Options at all gets. It never
// modifies cfg.
func (cfg Config) WithDefaults() Config {
	if cfg.Timeout == 0 {
		cfg.Timeout = config.Duration(defaultTimeout)
	}

	if cfg.MaxIdleConns == 0 {
		cfg.MaxIdleConns = defaultMaxIdleConns
	}

	if cfg.MaxIdleConnsPerHost == 0 {
		cfg.MaxIdleConnsPerHost = defaultMaxIdleConnsPerHost
	}

	return cfg
}

// Options expresses the config as the equivalent list of Options, which is how a
// Config reaches NewHTTPClient:
//
//	client, err := httpclient.NewHTTPClient(cfg.Options()...)
//
// Callers can append further Options to override individual settings. The
// Options carry cfg with its defaults applied (see WithDefaults); EnableTracing is
// applied as given, and DisableRedirects only when it is true. A nil Config
// yields no Options.
func (cfg *Config) Options() []Option {
	if cfg == nil {
		return nil
	}

	resolved := cfg.WithDefaults()

	opts := []Option{
		WithTimeout(resolved.Timeout.Duration()),
		WithMaxIdleConns(resolved.MaxIdleConns),
		WithMaxIdleConnsPerHost(resolved.MaxIdleConnsPerHost),
		WithTracing(resolved.EnableTracing),
	}

	// Not WithFollowRedirects(!DisableRedirects): a config that left the field
	// alone would then have asked a signing client to follow.
	if resolved.DisableRedirects {
		opts = append(opts, WithFollowRedirects(false))
	}

	return opts
}

// ValidateWithContext validates cfg with its defaults applied, so the zero
// Config — which builds a working client — also validates.
func (cfg *Config) ValidateWithContext(ctx context.Context) error {
	resolved := cfg.WithDefaults()

	return validation.ValidateStructWithContext(ctx, &resolved,
		validation.Field(&resolved.Timeout, validation.Min(time.Millisecond)),
		validation.Field(&resolved.MaxIdleConns, validation.Min(1)),
		validation.Field(&resolved.MaxIdleConnsPerHost, validation.Min(1)),
	)
}
