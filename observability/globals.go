package observability

import (
	"github.com/primandproper/primitives-go/v3/observability/tracing"

	"go.opentelemetry.io/otel"
	"go.opentelemetry.io/otel/propagation"
)

// InstallGlobals makes p the process's OpenTelemetry globals: the tracer
// provider, the meter provider, the error handler, and the propagator.
//
// The propagator is the one a service cannot do without. This module's HTTP and
// gRPC instrumentation is handed its providers but takes the propagator from the
// global, whose default does nothing, so until this runs every hop starts a new
// trace. It is W3C trace context and baggage whichever tracing provider is
// configured, and is installed even when there is none, so that a service which
// records no spans still passes its caller's trace along.
//
// The globals are process-wide, so call this once, from whatever wires the
// process up. No constructor in this module does it, NewPillars included, which
// is what lets two sets of pillars be built in one process without the last one
// winning. RegisterPillars is the exception, being that wiring.
//
// A pillar p does not hold leaves its global as it was. A nil p installs only
// the propagator.
func InstallGlobals(p *Pillars) {
	logger, tracerProvider, metricsProvider := p.Deps()

	otel.SetTextMapPropagator(propagation.NewCompositeTextMapPropagator(propagation.TraceContext{}, propagation.Baggage{}))

	// Reports false, and leaves OpenTelemetry's own handler in place, when there
	// is no logger to report through.
	tracing.SetGlobalErrorHandler(logger)

	if tracerProvider != nil {
		otel.SetTracerProvider(tracerProvider)
	}

	if metricsProvider != nil {
		otel.SetMeterProvider(metricsProvider.MeterProvider())
	}
}
