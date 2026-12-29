package backenderr

import (
	"strings"
	"testing"
	"unicode/utf8"

	searchfilter "github.com/primandproper/primitives-go/v3/search/filter"

	"github.com/shoenig/test"
)

func TestText(T *testing.T) {
	T.Parallel()

	T.Run("leaves a short message as it is", func(t *testing.T) {
		t.Parallel()

		test.EqOp(t, "all shards failed", Text(" all shards failed\n", "alice@example.com"))
	})

	T.Run("cuts a long one on a rune boundary", func(t *testing.T) {
		t.Parallel()

		got := Text("a" + strings.Repeat("é", 1<<19))
		test.LessEq(t, MaxBytes, len(got))
		test.True(t, utf8.ValidString(got))
	})

	T.Run("removes what was searched for however it is spelled", func(t *testing.T) {
		t.Parallel()

		got := Text(`"query":"say \"hi\" to a@b.c","params":"query=say+%22hi%22+to+a%40b.c", say "hi" to a@b.c`, `say "hi" to a@b.c`)
		test.EqOp(t, `"query":"[redacted]","params":"query=[redacted]", [redacted]`, got)
	})

	T.Run("removes a string that contains another whole", func(t *testing.T) {
		t.Parallel()

		test.EqOp(t, "no [redacted]", Text("no alice@example.com", "alice", "alice@example.com"))
	})

	T.Run("removes before it cuts", func(t *testing.T) {
		t.Parallel()

		got := Text(strings.Repeat("x", MaxBytes-5)+"alice@example.com", "alice@example.com")
		test.StrNotContains(t, got, "alice")
	})

	T.Run("ignores strings too short to be anyone's", func(t *testing.T) {
		t.Parallel()

		test.EqOp(t, "all shards failed", Text("all shards failed", "", "a", "al"))
	})
}

func TestFilterStrings(T *testing.T) {
	T.Parallel()

	T.Run("finds strings at every depth, and nothing else", func(t *testing.T) {
		t.Parallel()

		filter := searchfilter.And(searchfilter.Eq("f", "one"), searchfilter.Not(searchfilter.In("g", 2, "three", true)))
		test.Eq(t, []string{"one", "three"}, FilterStrings(filter))
	})

	T.Run("has none for a filter that is not sent", func(t *testing.T) {
		t.Parallel()

		test.SliceEmpty(t, FilterStrings(searchfilter.Filter{}))
		test.SliceEmpty(t, FilterStrings(searchfilter.Eq("not a field", "one")))
	})
}
