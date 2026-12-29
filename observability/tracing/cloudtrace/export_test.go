package cloudtrace

import (
	"context"

	sdktrace "go.opentelemetry.io/otel/sdk/trace"
)

// NewTracerProviderForTest is SetupCloudTrace with the exporter supplied, so a
// test can use the rest of it without reaching GCP.
func NewTracerProviderForTest(ctx context.Context, serviceName string, probability float64, exporter sdktrace.SpanExporter) (*sdktrace.TracerProvider, error) {
	return newTracerProvider(ctx, serviceName, probability, exporter)
}
