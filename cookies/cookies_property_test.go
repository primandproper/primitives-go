package cookies_test

import (
	"testing"
	"time"

	"github.com/primandproper/primitives-go/v3/config"
	"github.com/primandproper/primitives-go/v3/cookies"
	"github.com/primandproper/primitives-go/v3/testutils/gen"

	"github.com/shoenig/test"
	"github.com/shoenig/test/must"
	"pgregory.net/rapid"
)

// TestProperty_CookieManager_RoundTrip checks that a value decodes to itself
// under the name it was encoded for, whichever of the ring's keys is current by
// then, and under no other name.
func TestProperty_CookieManager_RoundTrip(T *testing.T) {
	T.Parallel()

	rapid.Check(T, func(t *rapid.T) {
		spec := gen.Ring().Draw(t, "ring")
		name := rapid.String().Draw(t, "name")
		otherName := rapid.String().Filter(func(s string) bool { return s != name }).Draw(t, "otherName")
		value := rapid.MapOfN(rapid.String(), rapid.Int64(), 0, 10).Draw(t, "value")
		cfg := &cookies.Config{Lifetime: config.Duration(time.Hour)}

		ring, err := spec.Build(spec.Current)
		must.NoError(t, err)

		writer, err := cookies.NewManager(cfg, ring)
		must.NoError(t, err)

		encoded, err := writer.Encode(t.Context(), name, value)
		must.NoError(t, err)

		rotated, err := spec.Build(rapid.SampledFrom(spec.IDs()).Draw(t, "rotatedTo"))
		must.NoError(t, err)

		reader, err := cookies.NewManager(cfg, rotated)
		must.NoError(t, err)

		var actual map[string]int64
		must.NoError(t, reader.Decode(t.Context(), name, encoded, &actual))
		test.Eq(t, value, actual)

		test.Error(t, reader.Decode(t.Context(), otherName, encoded, &actual))
	})
}
