package o11yutils

import (
	"testing"

	"github.com/shoenig/test"
	sdktrace "go.opentelemetry.io/otel/sdk/trace"
	"go.opentelemetry.io/otel/trace"
)

func TestOtelSampler(T *testing.T) {
	T.Parallel()

	// A trace ID whose low bytes are all ones is the last one a ratio admits, so
	// anything under a probability of 1 refuses it.
	traceID := trace.TraceID{0xff, 0xff, 0xff, 0xff, 0xff, 0xff, 0xff, 0xff, 0xff, 0xff, 0xff, 0xff, 0xff, 0xff, 0xff, 0xff}

	parent := func(flags trace.TraceFlags) *trace.SpanContext {
		sc := trace.NewSpanContext(trace.SpanContextConfig{
			TraceID:    traceID,
			SpanID:     trace.SpanID{1},
			TraceFlags: flags,
			Remote:     true,
		})

		return &sc
	}

	for name, tc := range map[string]struct {
		parent      *trace.SpanContext
		probability float64
		expected    sdktrace.SamplingDecision
	}{
		"a sampled parent is followed despite a low probability":     {parent: parent(trace.FlagsSampled), probability: 0.01, expected: sdktrace.RecordAndSample},
		"an unsampled parent is followed despite a probability of 1": {parent: parent(0), probability: 1, expected: sdktrace.Drop},
		"a new trace is sampled at a probability of 1":               {probability: 1, expected: sdktrace.RecordAndSample},
		"a new trace is dropped at a probability of 0":               {probability: 0, expected: sdktrace.Drop},
		"a new trace is decided by the probability":                  {probability: 0.01, expected: sdktrace.Drop},
	} {
		T.Run(name, func(t *testing.T) {
			t.Parallel()

			ctx := t.Context()
			if tc.parent != nil {
				ctx = trace.ContextWithSpanContext(ctx, *tc.parent)
			}

			result := OtelSampler(tc.probability).ShouldSample(sdktrace.SamplingParameters{ParentContext: ctx, TraceID: traceID})
			test.EqOp(t, tc.expected, result.Decision)
		})
	}
}
