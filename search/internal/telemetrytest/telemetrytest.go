// Package telemetrytest captures what a search backend writes to its logs and spans, so
// a test can check that what was searched for is in neither.
package telemetrytest

import (
	"bytes"
	"fmt"
	"testing"

	"github.com/primandproper/primitives-go/v3/observability"
	"github.com/primandproper/primitives-go/v3/observability/logging"
	loggingslog "github.com/primandproper/primitives-go/v3/observability/logging/slog"

	"go.opentelemetry.io/otel/attribute"
	sdktrace "go.opentelemetry.io/otel/sdk/trace"
	"go.opentelemetry.io/otel/sdk/trace/tracetest"
)

// Email is the search text the backends' tests look for afterwards.
const Email = "alice@example.com"

// Capture is a real Observer whose output is kept. It is not for concurrent use.
type Capture struct {
	Observer observability.Observer

	spans *tracetest.SpanRecorder
	logs  bytes.Buffer
}

// New returns a Capture that logs at the debug level and samples every span.
func New(t *testing.T) *Capture {
	t.Helper()

	c := &Capture{spans: tracetest.NewSpanRecorder()}
	c.Observer = observability.NewObserver(
		t.Name(),
		loggingslog.NewSlogLogger(logging.DebugLevel, loggingslog.WithWriter(&c.logs)),
		sdktrace.NewTracerProvider(sdktrace.WithSpanProcessor(c.spans)),
	)

	return c
}

// Logs returns every log line written.
func (c *Capture) Logs() string {
	return c.logs.String()
}

// Spans renders the name, attributes, events and status of every ended span.
func (c *Capture) Spans() string {
	var b bytes.Buffer
	for _, span := range c.spans.Ended() {
		fmt.Fprintf(&b, "%s %+v\n", span.Name(), span.Status())
		writeAttributes(&b, span.Attributes())

		events := span.Events()
		for i := range events {
			fmt.Fprintf(&b, "%s\n", events[i].Name)
			writeAttributes(&b, events[i].Attributes)
		}
	}

	return b.String()
}

func writeAttributes(b *bytes.Buffer, attributes []attribute.KeyValue) {
	for i := range attributes {
		fmt.Fprintf(b, "%s=%s\n", attributes[i].Key, attributes[i].Value.String())
	}
}
