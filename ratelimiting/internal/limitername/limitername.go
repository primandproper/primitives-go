// Package limitername holds the one rule for what a rate limiter may be called.
//
// ratelimiting/redis writes the name into its Redis keys, and
// ratelimiting/config accepts it for every provider. Both read the rule from
// here, so a name one of them accepts is never one the other rejects.
package limitername

import (
	"strings"
	"unicode"

	"github.com/primandproper/primitives-go/v3/errors"
)

// Validate reports whether value is a usable limiter name: a string that is not
// empty and holds no colon or whitespace. Its signature is the one
// validation.By takes.
//
// The colon is what separates the name from the caller's key in Redis. A name
// holding one could spell another limiter's name and the start of its keys.
func Validate(value any) error {
	name, ok := value.(string)
	if !ok {
		return errors.Newf("limiter name is a %T, not a string", value)
	}

	if name == "" {
		return errors.New("a limiter name is required")
	}

	if strings.ContainsFunc(name, func(r rune) bool { return r == ':' || unicode.IsSpace(r) }) {
		return errors.Newf("limiter name %q contains a colon or whitespace", name)
	}

	return nil
}
