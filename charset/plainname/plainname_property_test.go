package plainname

import (
	"strings"
	"testing"

	"github.com/shoenig/test"
	"pgregory.net/rapid"
)

// The documented alphabet, spelled out rather than read from the charset sets
// the validator is built from: a property over the validator's own alphabet
// would agree with whatever that came to hold.
const (
	leadChars = "abcdefghijklmnopqrstuvwxyzABCDEFGHIJKLMNOPQRSTUVWXYZ_"
	nameChars = leadChars + "0123456789"
)

// followsRule reports whether name is what the package documents a plain name
// as: a letter or underscore, then letters, digits or underscores.
func followsRule(name string) bool {
	if name == "" || strings.IndexByte(leadChars, name[0]) < 0 {
		return false
	}

	for i := range len(name) {
		if strings.IndexByte(nameChars, name[i]) < 0 {
			return false
		}
	}

	return true
}

// TestProperty_Valid_AcceptsOnlyTheRule checks that an accepted name follows
// the rule and fits the bound. Beside arbitrary text it takes a legal name and
// splices every byte there is into one position of it, because a single
// character wrongly admitted is not something random text would often hold.
func TestProperty_Valid_AcceptsOnlyTheRule(T *testing.T) {
	T.Parallel()

	rapid.Check(T, func(t *rapid.T) {
		legal := rapid.StringMatching(`[A-Za-z_][A-Za-z0-9_]{0,11}`).Draw(t, "legal")
		at := rapid.IntRange(0, len(legal)).Draw(t, "at")
		maxLen := len(legal) + rapid.IntRange(-1, 2).Draw(t, "slack")

		names := []string{"", legal, rapid.String().Draw(t, "arbitrary")}
		for b := range 256 {
			names = append(names, legal[:at]+string([]byte{byte(b)})+legal[at:])
		}

		for _, name := range names {
			if Valid(name, maxLen) {
				test.True(t, followsRule(name), test.Sprintf("accepted %q", name))
				test.LessEq(t, maxLen, len(name), test.Sprintf("accepted %q", name))
			}
		}
	})
}

// TestProperty_Valid_AcceptsTheWholeAlphabet takes a legal name and puts every
// character of the alphabet at the end of it, and every one that may lead at
// the front, so that no single character's rejection depends on being drawn.
func TestProperty_Valid_AcceptsTheWholeAlphabet(T *testing.T) {
	T.Parallel()

	rapid.Check(T, func(t *rapid.T) {
		name := rapid.StringMatching(`[A-Za-z_][A-Za-z0-9_]{0,99}`).Draw(t, "name")

		// The bound is inclusive, so a name exactly at it is the case to draw.
		slack := rapid.IntRange(0, 10).Draw(t, "slack")

		names := []string{name}
		for _, c := range nameChars {
			names = append(names, name+string(c))
		}

		for _, c := range leadChars {
			names = append(names, string(c)+name)
		}

		for _, candidate := range names {
			maxLen := len(candidate) + slack
			test.True(t, Valid(candidate, maxLen), test.Sprintf("name %q, maxLen %d", candidate, maxLen))
		}
	})
}
