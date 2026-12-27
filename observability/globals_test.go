package observability

import (
	"context"
	"net/http"
	"net/http/httptest"
	"testing"

	"github.com/primandproper/primitives-go/v3/internal/duration"
	loggingcfg "github.com/primandproper/primitives-go/v3/observability/logging/config"
	loggingotelgrpc "github.com/primandproper/primitives-go/v3/observability/logging/otelgrpc"
	metricscfg "github.com/primandproper/primitives-go/v3/observability/metrics/config"
	metricsotelgrpc "github.com/primandproper/primitives-go/v3/observability/metrics/otelgrpc"
	"github.com/primandproper/primitives-go/v3/observability/tracing"
	tracingcfg "github.com/primandproper/primitives-go/v3/observability/tracing/config"
	"github.com/primandproper/primitives-go/v3/observability/tracing/oteltrace"
	"github.com/primandproper/primitives-go/v3/pointer"

	"github.com/samber/do/v2"
	"github.com/shoenig/test"
	"github.com/shoenig/test/must"
	"go.opentelemetry.io/otel"
	"go.opentelemetry.io/otel/log"
	"go.opentelemetry.io/otel/log/global"
	"go.opentelemetry.io/otel/metric"
	"go.opentelemetry.io/otel/propagation"
	"go.opentelemetry.io/otel/trace"
)

// The tests in this file read and write OpenTelemetry's process-globals, so none
// of them is parallel.

// otelGlobals is every global OpenTelemetry has.
type otelGlobals struct {
	tracerProvider trace.TracerProvider
	meterProvider  metric.MeterProvider
	loggerProvider log.LoggerProvider
	propagator     propagation.TextMapPropagator
	errorHandler   otel.ErrorHandler
}

func currentGlobals() otelGlobals {
	return otelGlobals{
		tracerProvider: otel.GetTracerProvider(),
		meterProvider:  otel.GetMeterProvider(),
		loggerProvider: global.GetLoggerProvider(),
		propagator:     otel.GetTextMapPropagator(),
		errorHandler:   otel.GetErrorHandler(),
	}
}

// sentinelPropagator is distinguishable from whatever InstallGlobals sets.
type sentinelPropagator struct{ propagation.TraceContext }

// isolateGlobals puts back whatever the test changes, and starts it with a
// propagator that is recognizably not the one InstallGlobals sets.
func isolateGlobals(t *testing.T) {
	t.Helper()

	previous := currentGlobals()
	t.Cleanup(func() {
		otel.SetTracerProvider(previous.tracerProvider)
		otel.SetMeterProvider(previous.meterProvider)
		global.SetLoggerProvider(previous.loggerProvider)
		otel.SetTextMapPropagator(previous.propagator)
		// OpenTelemetry's default handler forwards to the first one installed,
		// so it is not put back: that handler could be itself.
		otel.SetErrorHandler(otel.ErrorHandlerFunc(func(error) {}))
	})

	otel.SetTextMapPropagator(sentinelPropagator{})
}

// exportingConfig names a real provider for every pillar that has a global.
// Nothing listens at the endpoint, and nothing here waits to find that out.
func exportingConfig(t *testing.T) *Config {
	t.Helper()

	const endpoint = "localhost:4317"

	return &Config{
		Logging: loggingcfg.Config{
			Provider:    loggingcfg.ProviderOtelSlog,
			ServiceName: t.Name(),
			OtelSlog:    &loggingotelgrpc.Config{CollectorEndpoint: endpoint, Insecure: true},
		},
		Metrics: metricscfg.Config{
			Provider:    metricscfg.ProviderOtel,
			ServiceName: t.Name(),
			Enabled:     true,
			Otel: &metricsotelgrpc.Config{
				CollectorEndpoint:  endpoint,
				CollectionInterval: duration.Duration(1 << 40),
				Insecure:           true,
			},
		},
		Tracing: tracingcfg.Config{
			Provider:                  tracingcfg.ProviderOtel,
			ServiceName:               t.Name(),
			SpanCollectionProbability: pointer.To(1.0),
			Otel:                      &oteltrace.Config{CollectorEndpoint: endpoint, Insecure: true},
		},
	}
}

// abandonPillars releases what p holds without waiting on the absent collector.
func abandonPillars(t *testing.T, p *Pillars) {
	t.Helper()

	t.Cleanup(func() {
		ctx, cancel := context.WithCancel(context.Background())
		cancel()

		// Fails, because the final export has nowhere to go.
		_ = p.Shutdown(ctx)
	})
}

func testInstalled(t *testing.T, p *Pillars) {
	t.Helper()

	test.True(t, otel.GetTracerProvider() == trace.TracerProvider(p.TracerProvider), test.Sprint("tracer provider not installed"))
	test.True(t, otel.GetMeterProvider() == p.MetricsProvider.MeterProvider(), test.Sprint("meter provider not installed"))
	test.SliceContainsAll(t, otel.GetTextMapPropagator().Fields(), []string{"traceparent", "tracestate", "baggage"})

	_, ok := otel.GetErrorHandler().(*tracing.ErrorHandler)
	test.True(t, ok, test.Sprint("error handler not installed"))
}

//nolint:paralleltest // reads and writes OTel's process-globals.
func TestInstallGlobals(T *testing.T) {
	T.Run("NewPillars sets no global, and InstallGlobals sets them", func(t *testing.T) {
		isolateGlobals(t)

		before := currentGlobals()

		pillars, err := exportingConfig(t).NewPillars(t.Context())
		must.NoError(t, err)
		abandonPillars(t, pillars)

		after := currentGlobals()
		test.True(t, before.tracerProvider == after.tracerProvider, test.Sprint("NewPillars set the tracer provider"))
		test.True(t, before.meterProvider == after.meterProvider, test.Sprint("NewPillars set the meter provider"))
		test.True(t, before.loggerProvider == after.loggerProvider, test.Sprint("NewPillars set the logger provider"))
		test.True(t, before.propagator == after.propagator, test.Sprint("NewPillars set the propagator"))

		_, ok := after.errorHandler.(*tracing.ErrorHandler)
		test.False(t, ok, test.Sprint("NewPillars set the error handler"))

		InstallGlobals(pillars)
		testInstalled(t, pillars)
	})

	T.Run("absent pillars leave their globals alone", func(t *testing.T) {
		for name, pillars := range map[string]*Pillars{"nil": nil, "empty": {}} {
			t.Run(name, func(t *testing.T) {
				isolateGlobals(t)

				before := currentGlobals()

				InstallGlobals(pillars)

				test.True(t, before.tracerProvider == otel.GetTracerProvider())
				test.True(t, before.meterProvider == otel.GetMeterProvider())
				test.SliceContains(t, otel.GetTextMapPropagator().Fields(), "baggage")
			})
		}
	})
}

//nolint:paralleltest // reads and writes OTel's process-globals.
func TestRegisterPillars(T *testing.T) {
	T.Run("installs the globals when the pillars are resolved", func(t *testing.T) {
		isolateGlobals(t)

		i := do.New()
		do.ProvideValue[context.Context](i, t.Context())
		do.ProvideValue(i, exportingConfig(t))

		RegisterPillars(i)

		pillars, err := InvokePillars(i)
		must.NoError(t, err)
		abandonPillars(t, pillars)

		testInstalled(t, pillars)

		again, err := InvokePillars(i)
		must.NoError(t, err)
		test.True(t, pillars == again, test.Sprint("the pillars were built twice"))
	})

	T.Run("passes its options to NewPillars", func(t *testing.T) {
		isolateGlobals(t)

		var called bool

		i := do.New()
		do.ProvideValue[context.Context](i, t.Context())
		do.ProvideValue(i, &Config{Logging: loggingcfg.Config{Provider: loggingcfg.ProviderSlog}})

		RegisterPillars(i, WithLoggerOptions(loggingcfg.WithRequestIDFunc(func(*http.Request) string {
			called = true
			return "req-123"
		})))

		pillars, err := InvokePillars(i)
		must.NoError(t, err)

		pillars.Logger.WithRequest(httptest.NewRequestWithContext(t.Context(), http.MethodGet, "/", http.NoBody))
		test.True(t, called)
	})

	T.Run("installs nothing when the pillars cannot be built", func(t *testing.T) {
		isolateGlobals(t)

		i := do.New()
		do.ProvideValue[context.Context](i, t.Context())
		do.ProvideValue(i, &Config{Logging: loggingcfg.Config{Provider: "not-a-logger"}})

		RegisterPillars(i)

		_, err := InvokePillars(i)
		test.Error(t, err)

		_, ok := otel.GetTextMapPropagator().(sentinelPropagator)
		test.True(t, ok, test.Sprint("the propagator was installed"))
	})
}
