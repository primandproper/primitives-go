package encryption

import (
	"bytes"
	"testing"

	"github.com/shoenig/test"
	"github.com/shoenig/test/must"
	"pgregory.net/rapid"
)

// TestProperty_DecodeHeader_NeverPanics feeds the frame parser arbitrary bytes.
// A ciphertext is read back out of a database column or a message body, so the
// parser sees whatever is there, and every malformed input has to come back as
// an error rather than an index out of range.
//
// When it does accept the input, what it hands back has to be a partition of it:
// the header and body together are exactly the input, and the key ID is exactly
// the bytes the header's length byte names. A parser that returned a body
// overlapping the header, or a key ID one byte short, would still not panic.
func TestProperty_DecodeHeader_NeverPanics(T *testing.T) {
	T.Parallel()

	rapid.Check(T, func(t *rapid.T) {
		// Half the time, start from a well-formed version byte, so the parser
		// gets past its first check often enough to exercise the length
		// arithmetic rather than rejecting almost every input on byte zero.
		input := rapid.SliceOfN(rapid.Byte(), 0, 2*MaxKeyIDLength).Draw(t, "input")
		if len(input) > 0 && rapid.Bool().Draw(t, "wellFormedVersion") {
			input[0] = frameVersion
		}

		id, header, body, err := decodeHeader(input)
		if err != nil {
			test.EqOp(t, "", id)
			test.Nil(t, header)
			test.Nil(t, body)

			return
		}

		must.SliceNotEmpty(t, header)
		test.EqOp(t, frameVersion, header[0])
		test.EqOp(t, int(header[1]), len(id))
		test.Eq(t, []byte(id), header[headerOverhead:])
		test.Eq(t, input, append(bytes.Clone(header), body...))
	})
}

// TestProperty_EncodeHeader_RoundTrip checks that every key ID the frame admits
// decodes back out of the header it encodes to, whatever body follows it.
func TestProperty_EncodeHeader_RoundTrip(T *testing.T) {
	T.Parallel()

	rapid.Check(T, func(t *rapid.T) {
		id := KeyID(rapid.SliceOfN(rapid.Byte(), 1, MaxKeyIDLength).Draw(t, "id"))
		body := rapid.SliceOf(rapid.Byte()).Draw(t, "body")

		header, err := encodeHeader(id)
		must.NoError(t, err)

		gotID, gotHeader, gotBody, err := decodeHeader(append(bytes.Clone(header), body...))
		must.NoError(t, err)

		test.EqOp(t, id, gotID)
		test.Eq(t, header, gotHeader)
		test.Eq(t, body, gotBody)
	})
}
