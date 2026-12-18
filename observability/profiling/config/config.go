// Package profilingcfg selects and builds a profiling.Provider from
// configuration: Grafana Pyroscope, the Go-native pprof HTTP server, or no
// profiling at all.
//
// One of the four pillar config packages, so it has no WithPillars option —
// observability imports it to build a Pillars.
package profilingcfg

import (
	"context"
	"slices"

	"github.com/primandproper/primitives-go/v3/config/cfgnorm"
	"github.com/primandproper/primitives-go/v3/errors"
	"github.com/primandproper/primitives-go/v3/observability/logging"
	"github.com/primandproper/primitives-go/v3/observability/profiling"
	profilingnoop "github.com/primandproper/primitives-go/v3/observability/profiling/noop"
	"github.com/primandproper/primitives-go/v3/observability/profiling/pprof"
	"github.com/primandproper/primitives-go/v3/observability/profiling/pyroscope"

	validation "github.com/go-ozzo/ozzo-validation/v4"
)

const (
	// ProviderPyroscope represents Grafana Pyroscope.
	ProviderPyroscope = "pyroscope"
	// ProviderPprof represents Go-native pprof HTTP server.
	ProviderPprof = "pprof"
	// ProviderNoop, and the empty string, select no profiling at all. That is the
	// deliberate opt-out and stays supported; what is no longer supported is a
	// provider name this package does not recognize, which used to disable
	// profiling silently and looked exactly like the opt-out.
	ProviderNoop = "noop"
)

type (
	// Config contains settings related to profiling.
	Config struct {
		_           struct{}          `json:"-"           yaml:"-"`
		Pyroscope   *pyroscope.Config `env:",init"        envPrefix:"PYROSCOPE_"       json:"pyroscope,omitempty"   yaml:"pyroscope,omitempty"`
		Pprof       *pprof.Config     `env:",init"        envPrefix:"PPROF_"           json:"pprof,omitempty"       yaml:"pprof,omitempty"`
		ServiceName string            `env:"SERVICE_NAME" json:"serviceName,omitempty" yaml:"serviceName,omitempty"`
		Provider    string            `env:"PROVIDER"     json:"provider,omitempty"    yaml:"provider,omitempty"`
	}
)

// providers are every provider this package implements, plus the empty string,
// which selects no profiling — the deliberate opt-out. Validation and
// NewProfilingProvider both read it.
var providers = []string{"", ProviderNoop, ProviderPyroscope, ProviderPprof}

// WithDefaults returns a copy of c with the defaults of its selected provider
// applied. It never modifies c: the selected provider's sub-config is copied
// before it is defaulted, so nothing is written through a pointer c shares.
//
// Only the selected provider is defaulted. The unselected sub-configs are left
// exactly as they were, because validation asks whether they were configured
// at all, and a default written into one would answer yes on the operator's
// behalf.
func (c Config) WithDefaults() Config {
	switch cfgnorm.Provider(c.Provider) {
	case ProviderPyroscope:
		if c.Pyroscope != nil {
			pyroscopeCfg := c.Pyroscope.WithDefaults()
			c.Pyroscope = &pyroscopeCfg
		}
	case ProviderPprof:
		// No block at all is a pprof server on the default port, which is what
		// a deployment that named pprof and nothing else is asking for.
		var pprofCfg pprof.Config
		if c.Pprof != nil {
			pprofCfg = *c.Pprof
		}

		pprofCfg = pprofCfg.WithDefaults()
		c.Pprof = &pprofCfg
	}

	return c
}

// NewProfilingProvider provides a profiling provider based on config.
//
// Each provider is built into a variable and returned only once its error is
// known to be nil. The provider constructors return their own concrete types,
// so returning one straight through would convert a nil *pyroscope.Provider
// into a non-nil profiling.Provider on the error path, and a caller testing the
// result against nil would find a provider that panics on first use.
func (c *Config) NewProfilingProvider(ctx context.Context, opts ...Option) (profiling.Provider, error) {
	if c == nil {
		return nil, errors.ErrNilInputParameter
	}

	// EnsureLogger, not the raw option: the logger is optional now, and both
	// real providers log what they started.
	logger := logging.EnsureLogger(newOptions(opts).logger)

	p, err := cfgnorm.SelectProvider(c.Provider, providers, "profiling provider")
	if err != nil {
		return nil, err
	}

	// Everything below reads the defaulted copy; the caller's config, and the
	// sub-configs it points at, are never written to.
	resolved := c.WithDefaults()

	if err = resolved.ValidateWithContext(ctx); err != nil {
		return nil, errors.Wrap(err, "validating profiling config")
	}

	switch p {
	case ProviderPyroscope:
		// Validation requires the block for this provider, so this cannot be
		// nil. It used to be, and the answer was a noop provider — profiling
		// silently off for exactly the deployment that asked for it.
		p, provErr := pyroscope.NewProfilingProvider(ctx, logger, resolved.ServiceName, resolved.Pyroscope)
		if provErr != nil {
			return nil, provErr
		}

		return p, nil
	case ProviderPprof:
		// WithDefaults has supplied the block if the config had none.
		p, provErr := pprof.NewProfilingProvider(ctx, logger, resolved.Pprof)
		if provErr != nil {
			return nil, provErr
		}

		return p, nil
	case "", ProviderNoop:
		return profilingnoop.NewProvider(), nil
	default:
		return nil, errors.Wrapf(errors.ErrUnknownProvider, "profiling provider %q", c.Provider)
	}
}

var _ validation.ValidatableWithContext = (*Config)(nil)

// ValidateWithContext validates the config struct with its defaults applied.
// The release of unconfigured sub-configs below happens to the copy validation
// reads; c itself is not rewritten.
func (c *Config) ValidateWithContext(ctx context.Context) error {
	resolved := c.WithDefaults()

	// Release the sub-configs env parsing's ",init" allocated and nothing filled
	// in, so the Nil rules below read "the operator configured this" rather than
	// "env parsing ran".
	cfgnorm.ZeroToNil(&resolved.Pyroscope)
	cfgnorm.ZeroToNil(&resolved.Pprof)

	provider := cfgnorm.Provider(resolved.Provider)

	return validation.ValidateStructWithContext(ctx, &resolved,
		validation.Field(&resolved.Provider, validation.By(func(any) error {
			// Checked normalized, matching dispatch: validating the raw string
			// rejected "Pyroscope" while NewProfilingProvider built it.
			if !slices.Contains(providers, provider) {
				return errors.Wrapf(errors.ErrUnknownProvider, "profiling provider %q", resolved.Provider)
			}

			return nil
		})),
		validation.Field(&resolved.Pyroscope, validation.When(provider == ProviderPyroscope, validation.Required).Else(validation.Nil)),
		validation.Field(&resolved.Pprof, validation.When(provider == ProviderPyroscope || provider == "", validation.Nil)),
	)
}
