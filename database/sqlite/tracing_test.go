package sqlite

import (
	"context"
	"path/filepath"
	"slices"
	"strings"
	"testing"

	"github.com/primandproper/primitives-go/v3/observability/tracing"

	"github.com/shoenig/test"
	"github.com/shoenig/test/must"
	"go.opentelemetry.io/otel"
	"go.opentelemetry.io/otel/attribute"
	sdktrace "go.opentelemetry.io/otel/sdk/trace"
	"go.opentelemetry.io/otel/sdk/trace/tracetest"
)

// querySpanName is what otelsql names the span over a query.
const querySpanName = "sql.conn.query"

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

// carriesText reports whether any attribute of any ended span contains text,
// under whatever key.
func carriesText(recorder *tracetest.SpanRecorder, text string) bool {
	for _, span := range recorder.Ended() {
		attributes := span.Attributes()
		for i := range attributes {
			if strings.Contains(attributes[i].Value.String(), text) {
				return true
			}
		}
	}

	return false
}

// queryOnce builds a client and runs one query through it.
func queryOnce(t *testing.T, logQueries bool, opts ...Option) {
	t.Helper()

	client, err := NewDatabaseClient(t.Context(), &testClientConfig{
		connectionString: filepath.Join(t.TempDir(), "test.db"),
		maxPingAttempts:  1,
		logQueries:       logQueries,
	}, opts...)
	must.NoError(t, err)
	t.Cleanup(func() { _ = client.Close() })

	var got int
	must.NoError(t, client.Reader().QueryRowContext(t.Context(), "SELECT 1").Scan(&got))
	test.EqOp(t, 1, got)
}

func TestNewDatabaseClient_QuerySpans(T *testing.T) {
	T.Parallel()

	T.Run("reach the given provider without query text", func(t *testing.T) {
		t.Parallel()

		provider, recorder := recordingTracerProvider(t)
		queryOnce(t, false, WithTracerProvider(provider))

		test.SliceLen(t, 1, spansNamed(recorder, querySpanName))
		test.False(t, carriesText(recorder, "SELECT 1"))
		test.False(t, carriesText(recorder, "PRAGMA"))
	})

	T.Run("carry query text when the config asks for it", func(t *testing.T) {
		t.Parallel()

		provider, recorder := recordingTracerProvider(t)
		queryOnce(t, true, WithTracerProvider(provider))

		spans := spansNamed(recorder, querySpanName)
		must.SliceLen(t, 1, spans)
		test.True(t, slices.Contains(spans[0].Attributes(), attribute.String("db.query.text", "SELECT 1")))
	})
}

func TestClient_QuerySpanIsChildOfCallerSpan(T *testing.T) {
	T.Parallel()

	T.Run("standard", func(t *testing.T) {
		t.Parallel()

		provider, recorder := recordingTracerProvider(t)

		client, err := NewDatabaseClient(t.Context(), &testClientConfig{
			connectionString: filepath.Join(t.TempDir(), "test.db"),
			maxPingAttempts:  1,
		}, WithTracerProvider(provider))
		must.NoError(t, err)
		t.Cleanup(func() { _ = client.Close() })

		ctx, caller := provider.Tracer(t.Name()).Start(t.Context(), "caller")

		var got int
		must.NoError(t, client.Reader().QueryRowContext(ctx, "SELECT 1").Scan(&got))
		caller.End()

		spans := spansNamed(recorder, querySpanName)
		must.SliceLen(t, 1, spans)
		test.EqOp(t, caller.SpanContext().TraceID(), spans[0].SpanContext().TraceID())
		test.EqOp(t, caller.SpanContext().SpanID(), spans[0].Parent().SpanID())
	})
}

//nolint:paralleltest // it replaces the process-wide tracer provider.
func TestNewDatabaseClient_IgnoresGlobalTracerProvider(t *testing.T) {
	global := recordGlobalSpans(t)
	queryOnce(t, false)

	test.SliceEmpty(t, global.Ended())
}
