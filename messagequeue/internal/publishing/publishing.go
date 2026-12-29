// Package publishing holds what every messagequeue Publisher does to a message
// before handing it to its broker, so that the four agree on what a body is and
// how trace context travels.
package publishing

import (
	"bytes"
	"context"
	"encoding/json"
	"maps"

	"github.com/primandproper/primitives-go/v3/encoding"

	"go.opentelemetry.io/otel"
	"go.opentelemetry.io/otel/propagation"
)

// Body renders data as a message body: bytes as they are, anything else through
// encoder.
func Body(ctx context.Context, encoder encoding.ClientEncoder, data any) ([]byte, error) {
	switch raw := data.(type) {
	case []byte:
		return raw, nil
	case json.RawMessage:
		return raw, nil
	}

	var b bytes.Buffer
	if err := encoder.Encode(ctx, &b, data); err != nil {
		return nil, err
	}

	return b.Bytes(), nil
}

// Attributes returns attributes with ctx's trace context added, by the global
// propagator. It never writes to attributes, and returns an empty map when there
// is nothing to carry.
func Attributes(ctx context.Context, attributes map[string]string) map[string]string {
	carrier := make(propagation.MapCarrier, len(attributes)+2)
	maps.Copy(carrier, attributes)
	otel.GetTextMapPropagator().Inject(ctx, carrier)

	return carrier
}
