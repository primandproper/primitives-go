package httpclient

import (
	"errors"
	"net/http"
	"testing"

	"github.com/primandproper/primitives-go/v3/observability/tracing"

	"github.com/shoenig/test"
	"github.com/shoenig/test/must"
	"go.opentelemetry.io/contrib/instrumentation/net/http/otelhttp"
	"go.opentelemetry.io/otel/attribute"
	sdktrace "go.opentelemetry.io/otel/sdk/trace"
	"go.opentelemetry.io/otel/sdk/trace/tracetest"
	"go.opentelemetry.io/otel/trace"
)

const (
	spanSecretURL   = "https://user:pw@vendor.example/p?token=SECRET"
	spanRedactedURL = "https://vendor.example/p"
)

// exportedSpans sends one GET for spanSecretURL through the client build returns
// and hands back every span it exported.
func exportedSpans(t *testing.T, build func(*sdktrace.TracerProvider) *http.Client) tracetest.SpanStubs {
	t.Helper()

	exporter := tracetest.NewInMemoryExporter()
	provider := sdktrace.NewTracerProvider(sdktrace.WithSyncer(exporter))
	t.Cleanup(func() { _ = provider.Shutdown(t.Context()) })

	// The error is the caller's to have provoked; the span is what is under test.
	if resp, err := get(t.Context(), build(provider), spanSecretURL); err == nil {
		must.NoError(t, resp.Body.Close())
	}

	return exporter.GetSpans()
}

// clientSpan returns the one client span among spans.
func clientSpan(t *testing.T, spans tracetest.SpanStubs) *tracetest.SpanStub {
	t.Helper()

	var found []*tracetest.SpanStub
	for i := range spans {
		if spans[i].SpanKind == trace.SpanKindClient {
			found = append(found, &spans[i])
		}
	}
	must.SliceLen(t, 1, found)

	return found[0]
}

// splitURLFull returns every value span carries under url.full, and its
// remaining attributes.
func splitURLFull(span *tracetest.SpanStub) (urls []string, rest []attribute.KeyValue) {
	for i := range span.Attributes {
		attr := &span.Attributes[i]
		if attr.Key == "url.full" {
			urls = append(urls, attr.Value.AsString())
		} else {
			rest = append(rest, *attr)
		}
	}

	return urls, rest
}

// assertSpanURLRedacted checks the client span's url.full, and that no attribute
// on any span carries the query's value or the userinfo.
func assertSpanURLRedacted(t *testing.T, spans tracetest.SpanStubs) {
	t.Helper()

	urls, _ := splitURLFull(clientSpan(t, spans))
	test.Eq(t, []string{spanRedactedURL}, urls)

	for i := range spans {
		for j := range spans[i].Attributes {
			value := spans[i].Attributes[j].Value.String()
			test.StrNotContains(t, value, "SECRET")
			test.StrNotContains(t, value, "user:pw")
		}
	}
}

func answering(status int) http.RoundTripper {
	return roundTripperFunc(func(*http.Request) (*http.Response, error) {
		return response(status, "body"), nil
	})
}

func TestClient_spansCarryNoQueryValues(T *testing.T) {
	T.Parallel()

	for name, base := range map[string]http.RoundTripper{
		"a success":         answering(http.StatusOK),
		"an error status":   answering(http.StatusServiceUnavailable),
		"a transport error": roundTripperFunc(func(*http.Request) (*http.Response, error) { return nil, errors.New("connection reset by peer") }),
	} {
		T.Run(name, func(t *testing.T) {
			t.Parallel()

			spans := exportedSpans(t, func(provider *sdktrace.TracerProvider) *http.Client {
				return newClient(t, WithTransport(base), WithTracing(true), WithTracerProvider(provider))
			})
			assertSpanURLRedacted(t, spans)

			// otelhttp on its own is the reference: everything but url.full has
			// to come out as it would have without the redaction.
			plain := exportedSpans(t, func(provider *sdktrace.TracerProvider) *http.Client {
				return &http.Client{Transport: otelhttp.NewTransport(
					base,
					otelhttp.WithSpanNameFormatter(tracing.FormatSpan),
					otelhttp.WithTracerProvider(provider),
				)}
			})

			got, want := clientSpan(t, spans), clientSpan(t, plain)
			test.EqOp(t, want.Name, got.Name)
			test.EqOp(t, want.Status, got.Status)

			_, gotRest := splitURLFull(got)
			_, wantRest := splitURLFull(want)
			test.Eq(t, wantRest, gotRest)
		})
	}

	T.Run("beneath the resilience layers", func(t *testing.T) {
		t.Parallel()

		spans := exportedSpans(t, func(provider *sdktrace.TracerProvider) *http.Client {
			return newClient(t,
				WithTransport(answering(http.StatusOK)),
				WithTracing(true),
				WithTracerProvider(provider),
				WithRetryPolicy(&immediatePolicy{attempts: 2}),
			)
		})

		must.SliceLen(t, 2, spans)
		assertSpanURLRedacted(t, spans)
	})

	T.Run("the request itself keeps its query and userinfo", func(t *testing.T) {
		t.Parallel()

		var sent string
		exportedSpans(t, func(provider *sdktrace.TracerProvider) *http.Client {
			return newClient(t,
				WithTransport(roundTripperFunc(func(req *http.Request) (*http.Response, error) {
					sent = req.URL.String()

					return response(http.StatusOK, "body"), nil
				})),
				WithTracing(true),
				WithTracerProvider(provider),
			)
		})

		test.EqOp(t, spanSecretURL, sent)
	})
}

// otelhttp has at times emitted the legacy http.url beside url.full under this
// variable. The version in go.mod does not, so there is nothing for
// spanURLTransport to overwrite; this fails if an upgrade brings it back.
// It is not parallel because t.Setenv forbids it.
func TestClient_spansCarryNoQueryValues_duplicatedSemconv(t *testing.T) {
	t.Setenv("OTEL_SEMCONV_STABILITY_OPT_IN", "http/dup")

	assertSpanURLRedacted(t, exportedSpans(t, func(provider *sdktrace.TracerProvider) *http.Client {
		return newClient(t, WithTransport(answering(http.StatusOK)), WithTracing(true), WithTracerProvider(provider))
	}))
}
