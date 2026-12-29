package cloudtrace

import (
	"context"

	"github.com/primandproper/primitives-go/v3/errors"
	"github.com/primandproper/primitives-go/v3/observability/tracing"
	o11yutils "github.com/primandproper/primitives-go/v3/observability/utils"

	texporter "github.com/GoogleCloudPlatform/opentelemetry-operations-go/exporter/trace"
	sdktrace "go.opentelemetry.io/otel/sdk/trace"
)

// ErrNilConfig indicates SetupCloudTrace was called with no config. It is a
// named error rather than the nil pointer read that used to happen at
// cfg.ProjectID, which is what a deployment naming "cloudtrace" and supplying
// no cloudtrace block got.
var ErrNilConfig = errors.New("nil cloudtrace tracer config")

// SetupCloudTrace creates a new trace provider exporting to GCP Cloud Trace. It
// sets no OpenTelemetry global; observability.InstallGlobals does that.
//
// spanCollectionProbability decides only the traces that start here: a span
// whose parent was already sampled, or already not, follows its parent.
func SetupCloudTrace(ctx context.Context, serviceName string, spanCollectionProbability float64, cfg *Config) (tracing.Provider, error) {
	if cfg == nil {
		return nil, ErrNilConfig
	}

	exporter, err := texporter.New(texporter.WithProjectID(cfg.ProjectID))
	if err != nil {
		return nil, errors.Wrap(err, "setting up trace exporter")
	}

	tp, err := newTracerProvider(ctx, serviceName, spanCollectionProbability, exporter)
	if err != nil {
		return nil, err
	}

	return tp, nil
}

// newTracerProvider is everything SetupCloudTrace does once it has an exporter,
// apart so that a test can supply one that does not reach GCP.
func newTracerProvider(ctx context.Context, serviceName string, spanCollectionProbability float64, exporter sdktrace.SpanExporter) (*sdktrace.TracerProvider, error) {
	res, err := o11yutils.OtelResource(ctx, serviceName)
	if err != nil {
		return nil, err
	}

	return sdktrace.NewTracerProvider(
		sdktrace.WithBatcher(exporter),
		sdktrace.WithResource(res),
		sdktrace.WithSampler(o11yutils.OtelSampler(spanCollectionProbability)),
	), nil
}
