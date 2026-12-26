package cloudtrace_test

import (
	"net/http"
	"net/http/httptest"
	"testing"

	"github.com/primandproper/primitives-go/v3/httpclient"
	"github.com/primandproper/primitives-go/v3/observability"
	"github.com/primandproper/primitives-go/v3/observability/tracing/cloudtrace"
	"github.com/primandproper/primitives-go/v3/routing/backends/stdlib"

	"github.com/shoenig/test"
	"github.com/shoenig/test/must"
	"go.opentelemetry.io/otel"
	"go.opentelemetry.io/otel/sdk/trace/tracetest"
	"go.opentelemetry.io/otel/trace"
)

func TestSetupCloudTrace(T *testing.T) {
	T.Parallel()

	T.Run("with nil config", func(t *testing.T) {
		t.Parallel()

		actual, err := cloudtrace.SetupCloudTrace(t.Context(), t.Name(), 1, nil)
		test.ErrorIs(t, err, cloudtrace.ErrNilConfig)
		test.Nil(t, actual)
	})
}

// TestTraceContextPropagation sends a traced request through a service using the
// cloudtrace provider, and follows the trace out the other side.
//
//nolint:paralleltest // installs OTel's process-globals.
func TestTraceContextPropagation(t *testing.T) {
	const (
		traceID     = "4bf92f3577b34da6a3ce929d0e0e4736"
		callerSpan  = "00f067aa0ba902b7"
		traceparent = "00-" + traceID + "-" + callerSpan + "-01"
	)

	exporter := tracetest.NewInMemoryExporter()

	// A probability of zero, so that what is recorded is the caller's decision.
	provider, err := cloudtrace.NewTracerProviderForTest(t.Context(), t.Name(), 0, exporter)
	must.NoError(t, err)

	previousPropagator, previousProvider := otel.GetTextMapPropagator(), otel.GetTracerProvider()
	t.Cleanup(func() {
		otel.SetTextMapPropagator(previousPropagator)
		otel.SetTracerProvider(previousProvider)
	})

	observability.InstallGlobals(&observability.Pillars{TracerProvider: provider})

	var received string

	downstream := httptest.NewServer(http.HandlerFunc(func(_ http.ResponseWriter, req *http.Request) {
		received = req.Header.Get("traceparent")
	}))
	t.Cleanup(downstream.Close)

	client, err := httpclient.NewHTTPClient(httpclient.WithTracing(true), httpclient.WithTracerProvider(provider))
	must.NoError(t, err)

	backend := stdlib.NewBackend(&stdlib.Config{ServiceName: t.Name()}, stdlib.WithTracerProvider(provider))
	backend.Handle(http.MethodGet, "/hop", http.HandlerFunc(func(res http.ResponseWriter, req *http.Request) {
		out, reqErr := http.NewRequestWithContext(req.Context(), http.MethodGet, downstream.URL, http.NoBody)
		if reqErr != nil {
			t.Error(reqErr)
			return
		}

		downstreamRes, doErr := client.Do(out)
		if doErr != nil {
			t.Error(doErr)
			return
		}

		test.NoError(t, downstreamRes.Body.Close())

		res.WriteHeader(http.StatusOK)
	}))

	req := httptest.NewRequestWithContext(t.Context(), http.MethodGet, "/hop", http.NoBody)
	req.Header.Set("traceparent", traceparent)

	res := httptest.NewRecorder()
	backend.Handler().ServeHTTP(res, req)
	must.EqOp(t, http.StatusOK, res.Code)

	must.NoError(t, provider.ForceFlush(t.Context()))

	var server, outgoing *tracetest.SpanStub

	spans := exporter.GetSpans()
	for i := range spans {
		test.EqOp(t, traceID, spans[i].SpanContext.TraceID().String())

		switch spans[i].SpanKind {
		case trace.SpanKindServer:
			server = &spans[i]
		case trace.SpanKindClient:
			outgoing = &spans[i]
		default:
		}
	}

	must.NotNil(t, server)
	must.NotNil(t, outgoing)
	test.EqOp(t, callerSpan, server.Parent.SpanID().String())
	test.EqOp(t, "00-"+traceID+"-"+outgoing.SpanContext.SpanID().String()+"-01", received)
}
