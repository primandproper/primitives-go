//go:build goexperiment.jsonv2

package config

import (
	"bytes"
	"encoding/json"
	jsonv2 "encoding/json/v2"
	stderrors "errors"
	"slices"
	"strings"

	"github.com/primandproper/primitives-go/v3/errors"
)

// nameJSONKey adds to err, the failure to decode contents, the path of the key
// whose value could not be read: "db.wait", or "servers.0.wait" for an array
// element. encoding/json returns the error from a type's own UnmarshalJSON or
// UnmarshalText verbatim, with nothing to say where the value was.
//
// It finds the path by decoding contents again into scratch, a new value of the
// type the first decode was into, with the one option that keeps positions on
// such errors. Only the position is taken from that second decode, so err stays
// what the caller matches and reads. An error with no key to name, such as a
// syntax error, and one that names its path already are returned as they are.
//
// That option also makes the second decode refuse things the first one allows,
// such as a struct with a json tag on an unexported field. Its position is used
// only when both decodes failed for the same reason, because a wrong key is worse
// than none.
func nameJSONKey(err error, contents []byte, scratch any) error {
	// The first decode checks the syntax of the whole value before it reads any
	// of it. This one would not, and could blame a key for a file that is
	// malformed further on.
	var value json.RawMessage
	if json.NewDecoder(bytes.NewReader(contents)).Decode(&value) != nil {
		return err
	}

	located, ok := stderrors.AsType[*jsonv2.SemanticError](
		jsonv2.Unmarshal(value, scratch, json.DefaultOptionsV1(), json.ReportErrorsWithLegacySemantics(false)),
	)
	if !ok || located.JSONPointer == "" {
		return err
	}

	if !sameJSONFailure(err, located) {
		return err
	}

	// encoding/json reports a plain type mismatch with its path. One that came out
	// of a type's own method has a path relative to that value, and is not it.
	mismatch, isMismatch := stderrors.AsType[*json.UnmarshalTypeError](err)
	_, fromMethod := stderrors.AsType[*json.UnmarshalTypeError](located.Err)

	if isMismatch && !fromMethod && mismatch.Field == stdlibFieldPath(string(located.JSONPointer)) {
		return err
	}

	path := strings.Join(slices.Collect(located.JSONPointer.Tokens()), ".")

	return errors.Wrapf(err, "key %q", path)
}

// sameJSONFailure reports whether located, from the second decode, is the failure
// the first decode returned as err. The two decodes build their errors separately,
// so a cause is compared by its text.
func sameJSONFailure(err error, located *jsonv2.SemanticError) bool {
	if located.Err != nil {
		return strings.HasSuffix(err.Error(), located.Err.Error())
	}

	// With no cause, the JSON value did not fit the Go type.
	mismatch, ok := stderrors.AsType[*json.UnmarshalTypeError](err)

	return ok && mismatch.Type == located.GoType &&
		strings.HasSuffix(stdlibFieldPath(string(located.JSONPointer)), mismatch.Field)
}

// stdlibFieldPath spells a JSON pointer as json.UnmarshalTypeError.Field does,
// which leaves the pointer's escapes in place.
func stdlibFieldPath(pointer string) string {
	return strings.ReplaceAll(strings.TrimPrefix(pointer, "/"), "/", ".")
}
