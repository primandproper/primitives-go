package oteltrace

import (
	"context"

	"github.com/primandproper/primitives-go/v3/errors"
	"github.com/primandproper/primitives-go/v3/observability/tracing"
	o11yutils "github.com/primandproper/primitives-go/v3/observability/utils"

	"go.opentelemetry.io/otel/exporters/otlp/otlptrace"
	"go.opentelemetry.io/otel/exporters/otlp/otlptrace/otlptracegrpc"
	sdktrace "go.opentelemetry.io/otel/sdk/trace"
)

// ErrNilConfig indicates SetupOtelGRPC was called with no config. It is a named
// error rather than the nil pointer read that used to happen at
// c.CollectorEndpoint, which is what a deployment naming "otelgrpc" and
// supplying no otelgrpc block got. The metrics twin has always reported this.
var ErrNilConfig = errors.New("nil oteltrace tracer config")

// SetupOtelGRPC creates a new trace provider exporting to an OTLP collector over
// gRPC. It sets no OpenTelemetry global; observability.InstallGlobals does that.
//
// collectionProbability decides only the traces that start here: a span whose
// parent was already sampled, or already not, follows its parent.
func SetupOtelGRPC(ctx context.Context, serviceName string, collectionProbability float64, c *Config) (tracing.Provider, error) {
	if c == nil {
		return nil, ErrNilConfig
	}

	res, err := o11yutils.OtelResource(ctx, serviceName)
	if err != nil {
		return nil, err
	}

	options := []otlptracegrpc.Option{
		otlptracegrpc.WithEndpoint(c.CollectorEndpoint),
	}

	if c.Insecure {
		options = append(options, otlptracegrpc.WithInsecure())
	}

	traceExp, err := otlptrace.New(ctx, otlptracegrpc.NewClient(options...))
	if err != nil {
		return nil, err
	}

	bsp := sdktrace.NewBatchSpanProcessor(traceExp)
	tracerProvider := sdktrace.NewTracerProvider(
		sdktrace.WithResource(res),
		sdktrace.WithSpanProcessor(bsp),
		sdktrace.WithSampler(o11yutils.OtelSampler(collectionProbability)),
	)

	return tracerProvider, nil
}
