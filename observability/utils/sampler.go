package o11yutils

import (
	sdktrace "go.opentelemetry.io/otel/sdk/trace"
)

// OtelSampler returns the sampler every tracer provider uses: a span with a
// parent takes the parent's decision, and probability decides only for a trace
// that starts here.
//
// Deciding again at each hop breaks traces. Two services with different
// probabilities would each keep a different subset, and a trace kept by one and
// dropped by the other arrives with holes in it.
func OtelSampler(probability float64) sdktrace.Sampler {
	return sdktrace.ParentBased(sdktrace.TraceIDRatioBased(probability))
}
