package ddl

import (
	"strings"
	"testing"

	"github.com/shoenig/test"
	"pgregory.net/rapid"
)

// The documented alphabet, spelled out rather than read from dialect's sets: a
// property over the validator's own alphabet would agree with whatever that
// came to hold.
const (
	leadChars = "abcdefghijklmnopqrstuvwxyzABCDEFGHIJKLMNOPQRSTUVWXYZ_"
	nameChars = leadChars + "0123456789"
)

// followsRule reports whether name is what the package documents a namespace
// as: a bare identifier fragment, or nothing at all.
func followsRule(name string) bool {
	if name == "" {
		return true
	}

	if strings.IndexByte(leadChars, name[0]) < 0 {
		return false
	}

	for i := range len(name) {
		if strings.IndexByte(nameChars, name[i]) < 0 {
			return false
		}
	}

	return true
}

// TestProperty_ValidNamespace_AcceptsOnlyTheRule checks that an accepted
// namespace follows the rule. Beside arbitrary text it takes a legal one and
// splices every byte there is into one position of it, because a single
// character wrongly admitted is not something random text would often hold.
//
// ValidNamespace answers the character question alone and leaves length to
// Schema.ValidatePrefix, so there is no length to check.
func TestProperty_ValidNamespace_AcceptsOnlyTheRule(T *testing.T) {
	T.Parallel()

	rapid.Check(T, func(t *rapid.T) {
		legal := rapid.StringMatching(`([A-Za-z_][A-Za-z0-9_]{0,11})?`).Draw(t, "legal")
		at := rapid.IntRange(0, len(legal)).Draw(t, "at")

		names := []string{rapid.String().Draw(t, "arbitrary")}
		for b := range 256 {
			names = append(names, legal[:at]+string([]byte{byte(b)})+legal[at:])
		}

		for _, name := range names {
			if ValidNamespace(name) {
				test.True(t, followsRule(name), test.Sprintf("accepted %q", name))
			}
		}
	})
}

// TestProperty_ValidNamespace_AcceptsTheWholeAlphabet takes a legal name and puts every
// character of the alphabet at the end of it, and every one that may lead at
// the front, so that no single character's rejection depends on being drawn.
//
// The empty namespace is legal and is checked by itself, since a digit put at
// the end of it would lead.
func TestProperty_ValidNamespace_AcceptsTheWholeAlphabet(T *testing.T) {
	T.Parallel()

	rapid.Check(T, func(t *rapid.T) {
		name := rapid.StringMatching(`[A-Za-z_][A-Za-z0-9_]{0,99}`).Draw(t, "namespace")

		test.True(t, ValidNamespace(""))
		test.True(t, ValidNamespace(name), test.Sprintf("namespace %q", name))

		for _, c := range nameChars {
			test.True(t, ValidNamespace(name+string(c)), test.Sprintf("namespace %q", name+string(c)))
		}

		for _, c := range leadChars {
			test.True(t, ValidNamespace(string(c)+name), test.Sprintf("namespace %q", string(c)+name))
		}
	})
}
