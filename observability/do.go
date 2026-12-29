package observability

import (
	"context"

	"github.com/primandproper/primitives-go/v3/config/injection"
	"github.com/primandproper/primitives-go/v3/errors"
	"github.com/primandproper/primitives-go/v3/observability/logging"
	loggingcfg "github.com/primandproper/primitives-go/v3/observability/logging/config"
	"github.com/primandproper/primitives-go/v3/observability/metrics"
	metricscfg "github.com/primandproper/primitives-go/v3/observability/metrics/config"
	"github.com/primandproper/primitives-go/v3/observability/profiling"
	profilingcfg "github.com/primandproper/primitives-go/v3/observability/profiling/config"
	"github.com/primandproper/primitives-go/v3/observability/tracing"
	tracingcfg "github.com/primandproper/primitives-go/v3/observability/tracing/config"

	"github.com/samber/do/v2"
)

// InvokePillars assembles whatever observability the injector has been given,
// requiring none of it.
//
// A registered *Pillars wins outright; otherwise each pillar is looked up on
// its own and left nil when absent. Nil is the point — every constructor in
// this module resolves an absent dependency to its noop, so a service that
// registers no observability at all wires up and runs silently instead of
// panicking on a do.MustInvoke for a provider it never wanted.
//
// A service that *is* registered but fails to build is a different matter, and
// is returned as an error rather than quietly treated as absent: a metrics
// provider whose exporter cannot reach its collector should surface, not
// degrade to a noop that looks configured. That includes a provider that fails
// because something *it* invoked was never registered — do reports that with
// the same not-found sentinel as an absent *Pillars, which is why every lookup
// here goes through injection.InvokeOptional rather than reading the sentinel.
func InvokePillars(i do.Injector) (*Pillars, error) {
	if p, err := injection.InvokeOptional[*Pillars](i); err != nil {
		return nil, errors.Wrap(err, "invoking observability pillars")
	} else if p != nil {
		return p, nil
	}

	p := &Pillars{}

	logger, err := injection.InvokeOptional[logging.Logger](i)
	if err != nil {
		return nil, errors.Wrap(err, "invoking logger")
	}
	p.Logger = logger

	tracerProvider, err := injection.InvokeOptional[tracing.Provider](i)
	if err != nil {
		return nil, errors.Wrap(err, "invoking tracer provider")
	}
	p.TracerProvider = tracerProvider

	metricsProvider, err := injection.InvokeOptional[metrics.Provider](i)
	if err != nil {
		return nil, errors.Wrap(err, "invoking metrics provider")
	}
	p.MetricsProvider = metricsProvider

	profiler, err := injection.InvokeOptional[profiling.Provider](i)
	if err != nil {
		return nil, errors.Wrap(err, "invoking profiler")
	}
	p.Profiler = profiler

	return p, nil
}

// RegisterPillars registers a *Pillars built from the injector's *Config, and
// installs it as the process's OpenTelemetry globals when it is first resolved.
// InvokePillars resolves it, so any component wired through the injector is
// enough to do that.
// Prerequisite: context.Context and *Config must be registered in the injector.
//
// It is the whole of a service's observability wiring. The per-pillar
// registrations (loggingcfg.RegisterLogger, tracingcfg.RegisterTracerProvider,
// and so on) are for a container that wants pillars individually; they install
// no globals, and InvokePillars prefers this bundle to them. Resolving a pillar
// both ways builds it twice, which for the pprof profiler is an error: the
// second finds the port taken.
func RegisterPillars(i do.Injector, opts ...PillarsOption) {
	do.Provide(i, func(i do.Injector) (*Pillars, error) {
		pillars, err := do.MustInvoke[*Config](i).NewPillars(do.MustInvoke[context.Context](i), opts...)
		if err != nil {
			return nil, err
		}

		InstallGlobals(pillars)

		return pillars, nil
	})
}

// RegisterO11yConfigs registers sub-configs extracted from *Config with the injector.
// This extracts sub-configs from the parent *Config and registers them with the injector.
// Prerequisite: *Config must be registered in the injector before calling this.
func RegisterO11yConfigs(i do.Injector) {
	do.Provide(i, func(i do.Injector) (*loggingcfg.Config, error) {
		cfg := do.MustInvoke[*Config](i)
		return &cfg.Logging, nil
	})
	do.Provide(i, func(i do.Injector) (*metricscfg.Config, error) {
		cfg := do.MustInvoke[*Config](i)
		return &cfg.Metrics, nil
	})
	do.Provide(i, func(i do.Injector) (*tracingcfg.Config, error) {
		cfg := do.MustInvoke[*Config](i)
		return &cfg.Tracing, nil
	})
	do.Provide(i, func(i do.Injector) (*profilingcfg.Config, error) {
		cfg := do.MustInvoke[*Config](i)
		return &cfg.Profiling, nil
	})
}
