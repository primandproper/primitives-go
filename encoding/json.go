package encoding

import (
	"encoding/json"
	stderrors "errors"
	"io"

	"github.com/primandproper/primitives-go/v3/errors"
)

// jsonStrictness says what decodeJSON does with an object field the destination
// has no place for.
type jsonStrictness bool

const (
	// rejectUnknownFields makes an unknown field an error, so a typo'd or stale
	// one surfaces instead of decoding to a zero value. Requests, DecodeBytes and
	// Decode use it.
	rejectUnknownFields jsonStrictness = true
	// ignoreUnknownFields drops an unknown field. Encoder.Unmarshal uses it,
	// because it reads documents other parties extend: a third party's response,
	// a config file written for a newer version.
	ignoreUnknownFields jsonStrictness = false
)

// errTrailingJSON is returned for input that continues after its first value.
var errTrailingJSON = errors.New("unexpected data after the JSON value")

// decodeJSON is the only JSON decoder in this package. It reads one value from r
// into dest and requires nothing but whitespace after it. Only the treatment of
// unknown fields is the caller's choice.
//
// dest may have been written to when the error is about what follows the value.
func decodeJSON(r io.Reader, strictness jsonStrictness, dest any) error {
	dec := json.NewDecoder(r)
	if strictness == rejectUnknownFields {
		dec.DisallowUnknownFields()
	}

	if err := dec.Decode(dest); err != nil {
		return err
	}

	_, err := dec.Token()
	if stderrors.Is(err, io.EOF) {
		return nil
	}

	// A token, or bytes that are not one, are trailing data. Any other error is
	// the reader's, such as a body limit reached after the value, and is kept for
	// the caller to match.
	if _, isSyntax := stderrors.AsType[*json.SyntaxError](err); err == nil || isSyntax {
		return errTrailingJSON
	}

	return errors.Wrap(err, "reading past the JSON value")
}
