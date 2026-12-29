package encryption

import (
	"testing"
	"unicode/utf8"

	"github.com/primandproper/primitives-go/v3/observability/metrics"
	metricsmock "github.com/primandproper/primitives-go/v3/observability/metrics/mock"

	"github.com/shoenig/test"
	"github.com/shoenig/test/must"
	"go.opentelemetry.io/otel/attribute"
	"go.opentelemetry.io/otel/metric"
	sdkmetric "go.opentelemetry.io/otel/sdk/metric"
	"go.opentelemetry.io/otel/sdk/metric/metricdata"
	sdktrace "go.opentelemetry.io/otel/sdk/trace"
	"go.opentelemetry.io/otel/sdk/trace/tracetest"
)

// ringTelemetry is what a ring exported, read back from the real SDK.
type ringTelemetry struct {
	reader *sdkmetric.ManualReader
	spans  *tracetest.InMemoryExporter
}

// newMeasuredRing builds a one-key ring reporting to the SDK's in-memory
// exporters.
func newMeasuredRing(t *testing.T, id KeyID) (*Keyring, *ringTelemetry) {
	t.Helper()

	telemetry := &ringTelemetry{
		reader: sdkmetric.NewManualReader(),
		spans:  tracetest.NewInMemoryExporter(),
	}

	meter := sdkmetric.NewMeterProvider(sdkmetric.WithReader(telemetry.reader)).Meter("test")

	ring, err := NewKeyring(id, []RingKey{{ID: id, Cipher: fakeCipher{tag: 1}}},
		WithTracerProvider(sdktrace.NewTracerProvider(sdktrace.WithSyncer(telemetry.spans))),
		WithMetricsProvider(&metricsmock.ProviderMock{
			NewInt64CounterFunc: func(name string, options ...metric.Int64CounterOption) (metrics.Int64Counter, error) {
				return meter.Int64Counter(name, options...)
			},
		}),
	)
	must.NoError(t, err)

	return ring, telemetry
}

// points returns the named counter's time series.
func (r *ringTelemetry) points(t *testing.T, name string) []metricdata.DataPoint[int64] {
	t.Helper()

	var collected metricdata.ResourceMetrics
	must.NoError(t, r.reader.Collect(t.Context(), &collected))

	for s := range collected.ScopeMetrics {
		scope := &collected.ScopeMetrics[s]

		for i := range scope.Metrics {
			if scope.Metrics[i].Name == name {
				sum, ok := scope.Metrics[i].Data.(metricdata.Sum[int64])
				must.True(t, ok)

				return sum.DataPoints
			}
		}
	}

	return nil
}

// spanStrings returns every string the exported spans carry, attributes and
// events included, and separately the key IDs among them.
func (r *ringTelemetry) spanStrings() (all, keyIDs []string) {
	collect := func(attrs []attribute.KeyValue) {
		for i := range attrs {
			value := attrs[i].Value.String()
			all = append(all, value)

			if attrs[i].Key == keyIDAttribute {
				keyIDs = append(keyIDs, value)
			}
		}
	}

	spans := r.spans.GetSpans()
	for s := range spans {
		span := &spans[s]

		all = append(all, span.Name, span.Status.Description)
		collect(span.Attributes)

		for i := range span.Events {
			all = append(all, span.Events[i].Name)
			collect(span.Events[i].Attributes)
		}
	}

	return all, keyIDs
}

// OTLP refuses a batch holding any string that is not valid UTF-8, and the key
// ID on a ciphertext is readable by the ring before it is authenticated.
func TestKeyring_telemetry(T *testing.T) {
	T.Parallel()

	T.Run("unknown key IDs share one series and are escaped on the span", func(t *testing.T) {
		t.Parallel()

		ring, telemetry := newMeasuredRing(t, "k1")

		for _, forged := range []KeyID{"\xff\xfe", "zz", "a\x00b"} {
			header, err := encodeHeader(forged)
			must.NoError(t, err)

			_, err = ring.Decrypt(t.Context(), header, nil)
			must.ErrorIs(t, err, ErrUnknownKeyID)
			test.True(t, utf8.ValidString(err.Error()))
		}

		points := telemetry.points(t, keyringName+"_unknown_key_ids")
		must.SliceLen(t, 1, points)
		test.EqOp(t, 3, points[0].Value)
		test.EqOp(t, 0, points[0].Attributes.Len())

		all, keyIDs := telemetry.spanStrings()
		test.Eq(t, []string{`\xff\xfe`, "zz", `a\x00b`}, keyIDs)

		for _, s := range all {
			test.True(t, utf8.ValidString(s), test.Sprintf("%q is not valid UTF-8", s))
		}
	})

	for _, tc := range []struct {
		name     string
		id       KeyID
		expected string
	}{
		{name: "an ordinary key ID is reported as it is", id: "2026-01/primary", expected: "2026-01/primary"},
		{name: "a ring key ID that is not UTF-8 is escaped", id: "\xff\xfe", expected: `\xff\xfe`},
	} {
		T.Run(tc.name, func(t *testing.T) {
			t.Parallel()

			ring, telemetry := newMeasuredRing(t, tc.id)

			ciphertext, err := ring.Encrypt(t.Context(), []byte("secret"), nil)
			must.NoError(t, err)

			_, err = ring.Decrypt(t.Context(), ciphertext, nil)
			must.NoError(t, err)

			for _, counter := range []string{"_encryptions", "_decryptions"} {
				points := telemetry.points(t, keyringName+counter)
				must.SliceLen(t, 1, points)

				value, ok := points[0].Attributes.Value(keyIDAttribute)
				must.True(t, ok)
				test.EqOp(t, tc.expected, value.AsString())
			}

			_, keyIDs := telemetry.spanStrings()
			test.Eq(t, []string{tc.expected, tc.expected}, keyIDs)
		})
	}
}
