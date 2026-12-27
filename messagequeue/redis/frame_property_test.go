package redis

import (
	"testing"

	"github.com/shoenig/test"
	"github.com/shoenig/test/must"
	"pgregory.net/rapid"
)

func TestProperty_Frame_RoundTrip(t *testing.T) {
	t.Parallel()

	rapid.Check(t, func(t *rapid.T) {
		header := frameHeader{
			ID:         rapid.String().Draw(t, "id"),
			Attributes: rapid.MapOf(rapid.String(), rapid.String()).Draw(t, "attributes"),
		}
		body := rapid.SliceOf(rapid.Byte()).Draw(t, "body")

		framed, err := frame(header, body)
		must.NoError(t, err)

		msg := unframe(string(framed))
		test.EqOp(t, header.ID, msg.ID)
		test.EqOp(t, string(body), string(msg.Body))
		test.MapLen(t, len(header.Attributes), msg.Attributes)

		for name, value := range header.Attributes {
			test.EqOp(t, value, msg.Attributes[name])
		}
	})
}

func Test_unframe(T *testing.T) {
	T.Parallel()

	for name, payload := range map[string]string{
		"another client's message": `{"name":"x"}`,
		"empty":                    "",
		"a prefix and no header":   framePrefix,
		"an unreadable header":     framePrefix + "nope\nbody",
	} {
		T.Run(name, func(t *testing.T) {
			t.Parallel()

			msg := unframe(payload)
			test.EqOp(t, payload, string(msg.Body))
			test.EqOp(t, "", msg.ID)
			test.EqOp(t, 1, msg.Attempt)
		})
	}
}
