package observability

import (
	"context"
	"time"

	"github.com/primandproper/primitives-go/v3/errors"
	"github.com/primandproper/primitives-go/v3/observability/logging"
	loggingcfg "github.com/primandproper/primitives-go/v3/observability/logging/config"
	"github.com/primandproper/primitives-go/v3/observability/metrics"
	metricscfg "github.com/primandproper/primitives-go/v3/observability/metrics/config"
	"github.com/primandproper/primitives-go/v3/observability/profiling"
	profilingcfg "github.com/primandproper/primitives-go/v3/observability/profiling/config"
	"github.com/primandproper/primitives-go/v3/observability/tracing"
	tracingcfg "github.com/primandproper/primitives-go/v3/observability/tracing/config"

	validation "github.com/go-ozzo/ozzo-validation/v4"
)

type (
	// Config contains settings about how we report our metrics.
	Config struct {
		_         struct{}            `json:"-"`
		Tracing   tracingcfg.Config   `envPrefix:"TRACING_"   json:"tracing,omitzero"`
		Logging   loggingcfg.Config   `envPrefix:"LOGGING_"   json:"logging,omitzero"`
		Profiling profilingcfg.Config `envPrefix:"PROFILING_" json:"profiling,omitzero"`
		Metrics   metricscfg.Config   `envPrefix:"METRICS_"   json:"metrics,omitzero"`
	}
)

var _ validation.ValidatableWithContext = (*Config)(nil)

// ValidateWithContext validates a Config struct.
//
// The sub-configs are struct values whose ValidateWithContext methods have
// pointer receivers. ozzo dereferences each field pointer to a value before
// checking for the ValidatableWithContext interface, so a bare
// validation.Field(&cfg.Logging) never invokes the sub-config's validation.
// Invoke each one explicitly instead.
func (cfg *Config) ValidateWithContext(ctx context.Context) error {
	return validation.ValidateStructWithContext(ctx, cfg,
		validation.Field(&cfg.Logging, validation.By(func(any) error { return cfg.Logging.ValidateWithContext(ctx) })),
		validation.Field(&cfg.Metrics, validation.By(func(any) error { return cfg.Metrics.ValidateWithContext(ctx) })),
		validation.Field(&cfg.Tracing, validation.By(func(any) error { return cfg.Tracing.ValidateWithContext(ctx) })),
		validation.Field(&cfg.Profiling, validation.By(func(any) error { return cfg.Profiling.ValidateWithContext(ctx) })),
	)
}

// Pillars holds the four observability pillars: logging, tracing, metrics, and profiling.
type Pillars struct {
	Logger          logging.Logger
	TracerProvider  tracing.Provider
	MetricsProvider metrics.Provider
	Profiler        profiling.Provider
}

// Deps returns the three pillars a component can be instrumented with, in the
// order every config subpackage's WithPillars option assigns them.
//
// It is nil-safe, which is the point: a caller that has no Pillars passes nil
// and gets three nil dependencies, each of which every constructor already
// resolves to its noop. That keeps the WithPillars option in ~25 config
// subpackages a single assignment instead of a nil check repeated per package.
//
// The profiler is deliberately absent. Nothing is instrumented with it — it is
// a process-wide agent that Pillars owns for shutdown, not a dependency a
// component takes.
func (p *Pillars) Deps() (logger logging.Logger, tracerProvider tracing.Provider, metricsProvider metrics.Provider) {
	if p == nil {
		return nil, nil, nil
	}

	return p.Logger, p.TracerProvider, p.MetricsProvider
}

// NewPillars creates and returns all four observability pillars.
//
// The whole config is validated before any of them is built, rather than
// leaving each constructor to validate its own on the way past. The pillars
// have side effects — a logger that opens an exporter connection, a profiler
// that starts an agent — and failing on the third one leaves the first two
// running with nothing to shut them down.
//
// It sets no OpenTelemetry global. Without a call to InstallGlobals, trace
// context is neither read from incoming requests nor written to outgoing ones.
func (cfg *Config) NewPillars(ctx context.Context, opts ...PillarsOption) (*Pillars, error) {
	if cfg == nil {
		return nil, errors.ErrNilInputParameter
	}

	if err := cfg.ValidateWithContext(ctx); err != nil {
		return nil, errors.Wrap(err, "validating observability config")
	}

	// Each pillar is recorded on p the moment it is built, so a failure further
	// down can shut down the ones already running. Validating the whole config
	// first — see above — removes the common cause of a partial build, but not
	// every cause: an exporter whose collector is unreachable is valid config
	// that fails at construction.
	//
	// What each one holds is why it matters. A tracer provider owns a batch
	// processor goroutine and an exporter's gRPC connection; a profiler owns an
	// agent reporting on an interval. Dropping the reference does not stop any of
	// them, so returning the error without unwinding leaves them running with
	// nothing left to shut them down.
	p := &Pillars{}

	abandon := func(err error, description string) (*Pillars, error) {
		wrapped := errors.Wrap(err, description)
		if shutdownErr := p.Shutdown(ctx); shutdownErr != nil {
			return nil, errors.Join(wrapped, errors.Wrap(shutdownErr, "shutting down partially built pillars"))
		}

		return nil, wrapped
	}

	logger, err := loggingcfg.NewLogger(ctx, &cfg.Logging, newPillarsOptions(opts).logger...)
	if err != nil {
		return abandon(err, "setting up logger")
	}
	p.Logger = logger

	tracerProvider, err := cfg.Tracing.NewTracerProvider(ctx, tracingcfg.WithLogger(logger))
	if err != nil {
		return abandon(err, "setting up tracer provider")
	}
	p.TracerProvider = tracerProvider

	metricsProvider, err := cfg.Metrics.NewMetricsProvider(ctx, metricscfg.WithLogger(logger))
	if err != nil {
		return abandon(err, "setting up metrics provider")
	}
	p.MetricsProvider = metricsProvider

	profiler, err := cfg.Profiling.NewProfilingProvider(ctx, profilingcfg.WithLogger(logger))
	if err != nil {
		return abandon(err, "setting up profiling provider")
	}
	p.Profiler = profiler

	return p, nil
}

// Shutdown gracefully stops the observability pillars, flushing any buffered
// telemetry so records are not dropped on exit. The logger is stopped last, so
// what the others log on the way down is kept. It is safe to call on a
// partially populated Pillars.
//
// When ctx has a deadline and the logger has records to flush, the other pillars
// get all but the last quarter of the time left, or all but the last five seconds
// if that is more. One that uses up its time, such as a pprof server with a CPU
// profile in progress, then does not cost the logger its final export.
func (p *Pillars) Shutdown(ctx context.Context) error {
	var errs []error

	logger, flushesLogs := p.Logger.(interface{ Shutdown(context.Context) error })

	loggerCtx := ctx
	if flushesLogs {
		var cancel context.CancelFunc
		ctx, cancel = reserveForLogger(ctx)
		defer cancel()
	}

	if p.TracerProvider != nil {
		// Flush first, then shut down: Shutdown stops the span processor and
		// closes the exporter connection, and a flush afterwards would have
		// nothing left to flush with.
		if err := p.TracerProvider.ForceFlush(ctx); err != nil {
			errs = append(errs, errors.Wrap(err, "flushing tracer provider"))
		}

		if err := p.TracerProvider.Shutdown(ctx); err != nil {
			errs = append(errs, errors.Wrap(err, "shutting down tracer provider"))
		}
	}

	if p.MetricsProvider != nil {
		if err := p.MetricsProvider.Shutdown(ctx); err != nil {
			errs = append(errs, errors.Wrap(err, "shutting down metrics provider"))
		}
	}

	if p.Profiler != nil {
		if err := p.Profiler.Shutdown(ctx); err != nil {
			errs = append(errs, errors.Wrap(err, "shutting down profiler"))
		}
	}

	// Last, because the others report through it while they stop: the profiler
	// logs that it did, and a failed final export reaches the error handler
	// InstallGlobals sets.
	if flushesLogs {
		if err := logger.Shutdown(loggerCtx); err != nil {
			errs = append(errs, errors.Wrap(err, "shutting down logger"))
		}
	}

	return errors.Join(errs...)
}

// maxLoggerReserve caps the time Shutdown holds back for the logger. A flush that
// needs longer than this is waiting on a collector that is not answering.
const maxLoggerReserve = 5 * time.Second

// reserveForLogger returns the context the pillars stopped before the logger are
// given. It ends early enough to leave the logger time of its own within ctx's
// deadline, so Shutdown as a whole still finishes when its caller said to. A ctx
// with no deadline sets no limit to share out, and its cancellation still applies.
func reserveForLogger(ctx context.Context) (context.Context, context.CancelFunc) {
	deadline, ok := ctx.Deadline()
	if !ok {
		return context.WithCancel(ctx)
	}

	return context.WithDeadline(ctx, deadline.Add(-min(time.Until(deadline)/4, maxLoggerReserve)))
}
