package tracingcfg

import (
	"context"

	"github.com/primandproper/primitives-go/v3/config/injection"
	"github.com/primandproper/primitives-go/v3/observability/logging"
	"github.com/primandproper/primitives-go/v3/observability/tracing"

	"github.com/samber/do/v2"
)

// RegisterTracerProvider registers a tracing.Provider with the injector.
//
// The logger is looked up optionally rather than through do.MustInvoke: a
// container that registers no logger still gets a tracer provider, which just
// says nothing about how it was set up.
//
// It sets no OpenTelemetry global, the propagator included.
// observability.RegisterPillars does; a container that registers the pillars one
// at a time calls observability.InstallGlobals itself.
func RegisterTracerProvider(i do.Injector) {
	do.Provide(i, func(i do.Injector) (tracing.Provider, error) {
		logger, err := injection.InvokeOptional[logging.Logger](i)
		if err != nil {
			return nil, err
		}

		return NewTracerProvider(
			do.MustInvoke[context.Context](i),
			do.MustInvoke[*Config](i),
			WithLogger(logger),
		)
	})
}
