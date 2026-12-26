package pathvalues

import (
	"fmt"
	"strings"
	"testing"

	"github.com/shoenig/test"
	"pgregory.net/rapid"
)

// TestProperty_Canonical_IgnoresHowAPathWasEscaped escapes a segment's bytes at
// random, and always those that need it.
func TestProperty_Canonical_IgnoresHowAPathWasEscaped(t *testing.T) {
	t.Parallel()

	rapid.Check(t, func(t *rapid.T) {
		segment := rapid.String().Draw(t, "segment")

		spell := func(label string) string {
			var out strings.Builder

			for i := range len(segment) {
				c := segment[i]
				if c == '/' || c == '%' || rapid.Bool().Draw(t, label) {
					fmt.Fprintf(&out, "%%%02x", c)
				} else {
					out.WriteByte(c)
				}
			}

			return out.String()
		}

		once := Canonical(spell("first"))

		test.EqOp(t, once, Canonical(spell("second")))
		test.EqOp(t, once, Canonical(once))
		test.EqOp(t, segment, Decode(once))
		test.StrNotContains(t, once, "/")
	})
}
