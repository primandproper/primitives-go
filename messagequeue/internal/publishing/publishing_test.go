package publishing_test

import (
	"encoding/json"
	"testing"

	"github.com/primandproper/primitives-go/v3/encoding"
	"github.com/primandproper/primitives-go/v3/messagequeue/internal/publishing"

	"github.com/shoenig/test"
	"github.com/shoenig/test/must"
	"go.opentelemetry.io/otel"
	"go.opentelemetry.io/otel/propagation"
	"go.opentelemetry.io/otel/trace"
)

func TestBody(T *testing.T) {
	T.Parallel()

	for name, tc := range map[string]struct {
		data     any
		expected string
	}{
		"bytes are sent as they are":    {data: []byte("raw"), expected: "raw"},
		"raw JSON is sent as it is":     {data: json.RawMessage(`{ "a": 1 }`), expected: `{ "a": 1 }`},
		"anything else is encoded":      {data: map[string]int{"a": 1}, expected: `{"a":1}`},
		"a string is a value to encode": {data: "raw", expected: `"raw"`},
	} {
		T.Run(name, func(t *testing.T) {
			t.Parallel()

			actual, err := publishing.Body(t.Context(), encoding.NewClientEncoder(encoding.ContentTypeJSON), tc.data)
			must.NoError(t, err)
			test.EqOp(t, tc.expected, string(actual))
		})
	}
}

func TestAttributes(T *testing.T) {
	T.Parallel()

	T.Run("replaces a trace context copied from a consumed message", func(t *testing.T) {
		t.Parallel()

		otel.SetTextMapPropagator(propagation.TraceContext{})

		ctx := trace.ContextWithSpanContext(t.Context(), trace.NewSpanContext(trace.SpanContextConfig{
			TraceID: trace.TraceID{1}, SpanID: trace.SpanID{2},
		}))
		given := map[string]string{"kind": "greeting", "traceparent": "stale"}

		actual := publishing.Attributes(ctx, given)

		test.EqOp(t, "greeting", actual["kind"])
		test.StrContains(t, actual["traceparent"], trace.TraceID{1}.String())
		test.EqOp(t, "stale", given["traceparent"])
	})
}
