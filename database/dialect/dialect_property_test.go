package dialect

import (
	"strings"
	"testing"

	"github.com/shoenig/test"
	"pgregory.net/rapid"
)

// The documented alphabet, spelled out rather than read from IdentifierChars:
// a property over the validator's own alphabet would agree with whatever that
// came to hold.
const (
	leadChars = "abcdefghijklmnopqrstuvwxyzABCDEFGHIJKLMNOPQRSTUVWXYZ_"
	nameChars = leadChars + "0123456789"
)

// followsRule reports whether name is what the package documents an identifier
// as: a bare name, optionally qualified by exactly one schema.
func followsRule(name string) bool {
	segments := strings.Split(name, ".")
	if len(segments) > 2 {
		return false
	}

	for _, segment := range segments {
		if segment == "" || strings.IndexByte(leadChars, segment[0]) < 0 {
			return false
		}

		for i := range len(segment) {
			if strings.IndexByte(nameChars, segment[i]) < 0 {
				return false
			}
		}
	}

	return true
}

// TestProperty_ValidIdentifier_AcceptsOnlyTheRule checks that an accepted name
// follows the rule. Beside arbitrary text it takes a legal name and splices
// every byte there is into one position of it, because a single character
// wrongly admitted is not something random text would often hold.
//
// ValidIdentifier documents no length limit, so there is none to check.
func TestProperty_ValidIdentifier_AcceptsOnlyTheRule(T *testing.T) {
	T.Parallel()

	rapid.Check(T, func(t *rapid.T) {
		legal := rapid.StringMatching(`([A-Za-z_][A-Za-z0-9_]{0,5}\.)?[A-Za-z_][A-Za-z0-9_]{0,5}`).Draw(t, "legal")
		at := rapid.IntRange(0, len(legal)).Draw(t, "at")

		names := []string{"", rapid.String().Draw(t, "arbitrary")}
		for b := range 256 {
			names = append(names, legal[:at]+string([]byte{byte(b)})+legal[at:])
		}

		for _, name := range names {
			if ValidIdentifier(name) {
				test.True(t, followsRule(name), test.Sprintf("accepted %q", name))
			}
		}
	})
}

// TestProperty_ValidIdentifier_AcceptsTheWholeAlphabet takes a legal name and puts every
// character of the alphabet at the end of it, and every one that may lead at
// the front, so that no single character's rejection depends on being drawn.
func TestProperty_ValidIdentifier_AcceptsTheWholeAlphabet(T *testing.T) {
	T.Parallel()

	rapid.Check(T, func(t *rapid.T) {
		name := rapid.StringMatching(`([A-Za-z_][A-Za-z0-9_]{0,99}\.)?[A-Za-z_][A-Za-z0-9_]{0,99}`).Draw(t, "name")

		test.True(t, ValidIdentifier(name), test.Sprintf("identifier %q", name))

		for _, c := range nameChars {
			test.True(t, ValidIdentifier(name+string(c)), test.Sprintf("identifier %q", name+string(c)))
		}

		for _, c := range leadChars {
			test.True(t, ValidIdentifier(string(c)+name), test.Sprintf("identifier %q", string(c)+name))
		}
	})
}
