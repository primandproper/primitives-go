package querygen

import (
	"regexp"
	"strings"
	"testing"
	"unicode/utf8"

	"github.com/primandproper/primitives-go/v3/database/dialect"

	"github.com/shoenig/test"
	"github.com/shoenig/test/must"
	"pgregory.net/rapid"
)

var escapeClause = regexp.MustCompile(`ESCAPE '(.)'\)`)

// emittedEscape reads the escape character out of the ESCAPE clause a rendered
// predicate carries, so the matcher below honors what the server is told rather
// than what LikeEscape says.
func emittedEscape(t *testing.T, predicate string) rune {
	t.Helper()

	found := escapeClause.FindStringSubmatch(predicate)
	must.SliceLen(t, 2, found, must.Sprintf("no ESCAPE clause in %q", predicate))

	escape, _ := utf8.DecodeRuneInString(found[1])

	return escape
}

// likeMatches is SQL's LIKE: % is any run of characters, _ is any one, and the
// character after escape is itself. It compares case-sensitively, since how a
// server folds case is its collation's business and not the escaping's. A
// pattern ending in a bare escape, an error on Postgres, matches nothing.
func likeMatches(s, pattern []rune, escape rune) bool {
	if len(pattern) == 0 {
		return len(s) == 0
	}

	switch pattern[0] {
	case escape:
		return len(pattern) > 1 && len(s) > 0 && s[0] == pattern[1] && likeMatches(s[1:], pattern[2:], escape)
	case '%':
		for i := range len(s) + 1 {
			if likeMatches(s[i:], pattern[1:], escape) {
				return true
			}
		}

		return false
	case '_':
		return len(s) > 0 && likeMatches(s[1:], pattern[1:], escape)
	default:
		return len(s) > 0 && s[0] == pattern[0] && likeMatches(s[1:], pattern[1:], escape)
	}
}

// TestLikeMatches holds the matcher to LIKE's own rules, since the property is
// only as good as it is.
func TestLikeMatches(t *testing.T) {
	t.Parallel()

	for _, tc := range []struct {
		s, pattern string
		want       bool
	}{
		{"", "", true},
		{"", "%", true},
		{"", "_", false},
		{"abc", "a%", true},
		{"abc", "%b%", true},
		{"abc", "a_c", true},
		{"abc", "a_", false},
		{"abc", "ABC", false},
		{"a%c", "a!%c", true},
		{"abc", "a!%c", false},
		{"a_", "a!_", true},
		{"ab", "a!_", false},
		{"a!", "a!!", true},
		{"a!", "a!", false},
	} {
		test.EqOp(t, tc.want, likeMatches([]rune(tc.s), []rune(tc.pattern), '!'),
			test.Sprintf("%q LIKE %q", tc.s, tc.pattern))
	}
}

// TestProperty_ContainsPattern_MatchesExactlySubstrings checks that a term's
// pattern matches the values that contain the term and no others.
//
// Terms and values are drawn mostly from a five-letter alphabet holding every
// special character, because over arbitrary text a value almost never contains
// a term and a wildcard left unescaped would rarely have anything to match.
// Values are valid UTF-8, which is what a text column holds. They are short
// because the matcher backtracks.
func TestProperty_ContainsPattern_MatchesExactlySubstrings(T *testing.T) {
	T.Parallel()

	const maxRunes = 8

	text := rapid.OneOf(
		rapid.StringOfN(rapid.SampledFrom([]rune("ab%_!")), 0, maxRunes, -1),
		rapid.StringN(0, maxRunes, -1),
	)

	for _, d := range []dialect.Dialect{dialect.Postgres, dialect.MySQL, dialect.SQLite} {
		T.Run(string(d), func(t *testing.T) {
			t.Parallel()

			escape := emittedEscape(t, For(d).ContainsCondition("things.name", "name_query"))

			rapid.Check(t, func(rt *rapid.T) {
				term := text.Draw(rt, "term")

				value := text.Draw(rt, "value")
				if rapid.Bool().Draw(rt, "containsTerm") {
					value += term + text.Draw(rt, "suffix")
				}

				pattern := ContainsPattern(term)

				test.EqOp(rt, strings.Contains(value, term), likeMatches([]rune(value), []rune(pattern), escape),
					test.Sprintf("%q LIKE %q", value, pattern))
			})
		})
	}
}
