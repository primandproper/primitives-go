package mysql

import (
	"context"
	"testing"

	"github.com/primandproper/primitives-go/v3/observability/tracing"

	"github.com/shoenig/test"
	"github.com/shoenig/test/must"
	"go.opentelemetry.io/otel"
	sdktrace "go.opentelemetry.io/otel/sdk/trace"
	"go.opentelemetry.io/otel/sdk/trace/tracetest"
)

// connectSpanName is what otelsql names the span over opening a connection.
const connectSpanName = "sql.connector.connect"

// recordingTracerProvider builds a tracing.Provider that keeps every span it is
// given, so a test can read back what the client emitted.
func recordingTracerProvider(t *testing.T) (tracing.Provider, *tracetest.SpanRecorder) {
	t.Helper()

	recorder := tracetest.NewSpanRecorder()
	provider := sdktrace.NewTracerProvider(sdktrace.WithSpanProcessor(recorder))

	t.Cleanup(func() {
		must.NoError(t, provider.Shutdown(context.Background()))
	})

	return provider, recorder
}

// recordGlobalSpans installs a recorder as OpenTelemetry's global tracer
// provider until the test ends. The global is process-wide, so a test calling
// this must not be parallel.
func recordGlobalSpans(t *testing.T) *tracetest.SpanRecorder {
	t.Helper()

	provider, recorder := recordingTracerProvider(t)
	previous := otel.GetTracerProvider()

	otel.SetTracerProvider(provider)
	t.Cleanup(func() { otel.SetTracerProvider(previous) })

	return recorder
}

// spansNamed collects the ended spans with the given name.
func spansNamed(recorder *tracetest.SpanRecorder, name string) []sdktrace.ReadOnlySpan {
	var matched []sdktrace.ReadOnlySpan

	for _, span := range recorder.Ended() {
		if span.Name() == name {
			matched = append(matched, span)
		}
	}

	return matched
}

// attemptQuery builds a client and runs a query that cannot reach a server. The
// attempt to connect is spanned either way, which is enough to see which
// provider the driver instrumentation resolved without needing a container;
// containers_test.go covers a query that succeeds.
func attemptQuery(t *testing.T, opts ...Option) {
	t.Helper()

	client, err := NewDatabaseClient(t.Context(), &testClientConfig{
		// Port 0 is never listening.
		connectionString: "test:test@tcp(127.0.0.1:0)/test",
		maxPingAttempts:  1,
	}, opts...)
	must.NoError(t, err)
	t.Cleanup(func() { _ = client.Close() })

	var got int
	must.Error(t, client.Reader().QueryRowContext(t.Context(), "SELECT 1").Scan(&got))
}

func TestNewDatabaseClient_DriverSpansReachGivenProvider(T *testing.T) {
	T.Parallel()

	T.Run("standard", func(t *testing.T) {
		t.Parallel()

		provider, recorder := recordingTracerProvider(t)
		attemptQuery(t, WithTracerProvider(provider))

		test.SliceNotEmpty(t, spansNamed(recorder, connectSpanName))
	})
}

//nolint:paralleltest // it replaces the process-wide tracer provider.
func TestNewDatabaseClient_IgnoresGlobalTracerProvider(t *testing.T) {
	global := recordGlobalSpans(t)
	attemptQuery(t)

	test.SliceEmpty(t, global.Ended())
}
