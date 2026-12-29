package tableaccess

import (
	"strings"
	"testing"

	"github.com/shoenig/test"
	"github.com/shoenig/test/must"
	"pgregory.net/rapid"
)

// grantPatternMatches is how MySQL matches a database name against the pattern
// a database-level GRANT stores: `_` is any one character, `%` is any run of
// them, and `\` makes the character after it literal. It is the model the
// property below is checked against, written to be obviously right rather than
// fast.
func grantPatternMatches(pattern, name []rune) bool {
	if len(pattern) == 0 {
		return len(name) == 0
	}

	switch pattern[0] {
	case '%':
		for i := 0; i <= len(name); i++ {
			if grantPatternMatches(pattern[1:], name[i:]) {
				return true
			}
		}

		return false
	case '_':
		return len(name) > 0 && grantPatternMatches(pattern[1:], name[1:])
	case '\\':
		if len(pattern) > 1 {
			pattern = pattern[1:]
		}
	}

	return len(name) > 0 && name[0] == pattern[0] && grantPatternMatches(pattern[1:], name[1:])
}

// unquoteBackticks undoes MySQL identifier quoting, reporting whether quoted was
// one well-formed backtick-quoted identifier: opened and closed by a backtick,
// with every backtick between them doubled.
func unquoteBackticks(quoted string) (string, bool) {
	if len(quoted) < 2 || quoted[0] != '`' || quoted[len(quoted)-1] != '`' {
		return "", false
	}

	inner := quoted[1 : len(quoted)-1]

	var out strings.Builder

	for i := 0; i < len(inner); i++ {
		if inner[i] == '`' {
			if i+1 >= len(inner) || inner[i+1] != '`' {
				return "", false
			}
			i++
		}

		out.WriteByte(inner[i])
	}

	return out.String(), true
}

// databaseName draws names a caller could pass to CreateDatabase, weighted
// heavily toward the characters that mean something in a GRANT pattern or in
// identifier quoting, since a name of plain letters exercises neither.
func databaseName() *rapid.Generator[string] {
	awkward := rapid.StringOf(rapid.SampledFrom([]rune{'a', 'B', '1', '_', '%', '\\', '`', '\'', '.', ' '}))

	return rapid.OneOf(awkward, rapid.String())
}

func TestGrantDatabasePattern(T *testing.T) {
	T.Parallel()

	tests := []struct {
		name     string
		input    string
		expected string
	}{
		{name: "plain name", input: "tenant", expected: "`tenant`"},
		{name: "underscore is escaped", input: "tenant_1", expected: "`tenant\\_1`"},
		{name: "percent is escaped", input: "a%b", expected: "`a\\%b`"},
		{name: "backslash is escaped", input: `a\b`, expected: "`a\\\\b`"},
		{name: "backtick is doubled", input: "a`b", expected: "`a``b`"},
		{name: "everything at once", input: "`_%\\", expected: "```\\_\\%\\\\`"},
	}

	for _, tt := range tests {
		T.Run(tt.name, func(t *testing.T) {
			t.Parallel()

			test.EqOp(t, tt.expected, grantDatabasePattern(tt.input))
		})
	}

	// The model is only worth checking against if it reproduces the bug: an
	// unescaped name really does match its neighbors.
	T.Run("the model reads an unescaped underscore as a wildcard", func(t *testing.T) {
		t.Parallel()

		test.True(t, grantPatternMatches([]rune("tenant_1"), []rune("tenantA1")))
		test.False(t, grantPatternMatches([]rune(`tenant\_1`), []rune("tenantA1")))
	})
}

// TestProperty_GrantDatabasePattern_MatchesOnlyItsName checks the two halves of
// what a database-level GRANT's name has to do: survive identifier quoting as
// one identifier, and, read as the pattern MySQL reads it as, match the database
// it names and no other.
func TestProperty_GrantDatabasePattern_MatchesOnlyItsName(t *testing.T) {
	t.Parallel()

	rapid.Check(t, func(t *rapid.T) {
		name := databaseName().Draw(t, "name")

		pattern, ok := unquoteBackticks(grantDatabasePattern(name))
		must.True(t, ok, must.Sprintf("not one well-formed quoted identifier: %s", grantDatabasePattern(name)))

		must.True(t, grantPatternMatches([]rune(pattern), []rune(name)),
			must.Sprintf("pattern %q does not match the name %q it was made from", pattern, name))

		// The neighbors worth trying are the ones a wildcard would reach: the
		// name with one character swapped, or with one dropped or added. A wholly
		// unrelated string is drawn too, for anything those miss.
		runes := []rune(name)
		others := []string{databaseName().Draw(t, "unrelated"), name + "x", "x" + name}

		if len(runes) > 0 {
			i := rapid.IntRange(0, len(runes)-1).Draw(t, "position")
			swap := rapid.SampledFrom([]rune{'a', 'Z', '_', '%', '\\', '`'}).Draw(t, "swap")

			swapped := append([]rune{}, runes...)
			swapped[i] = swap
			dropped := append(append([]rune{}, runes[:i]...), runes[i+1:]...)

			others = append(others, string(swapped), string(dropped))
		}

		for _, other := range others {
			test.EqOp(t, other == name, grantPatternMatches([]rune(pattern), []rune(other)),
				test.Sprintf("pattern %q for %q against %q", pattern, name, other))
		}
	})
}
