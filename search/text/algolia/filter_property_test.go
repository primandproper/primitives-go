package algolia

import (
	"slices"
	"testing"

	searchfilter "github.com/primandproper/primitives-go/v3/search/filter"

	"github.com/shoenig/test"
	"github.com/shoenig/test/must"
	"pgregory.net/rapid"
)

// generatedFilter draws a filter over three string fields. Numbers are left out:
// they would make most drawn filters ones Algolia refuses, and the rewrite under
// test does not look at values.
func generatedFilter(t *rapid.T, depth int) searchfilter.Filter {
	kinds := []string{"eq", "in", "and", "or", "not"}
	if depth == 0 {
		kinds = kinds[:2]
	}

	field := rapid.SampledFrom([]string{"f", "g", "h"})
	value := rapid.SampledFrom([]string{"a", "b", `") OR f:"a`})
	operands := func() []searchfilter.Filter {
		out := make([]searchfilter.Filter, rapid.IntRange(1, 3).Draw(t, "operands"))
		for n := range out {
			out[n] = generatedFilter(t, depth-1)
		}
		return out
	}

	switch rapid.SampledFrom(kinds).Draw(t, "kind") {
	case "eq":
		return searchfilter.Eq(field.Draw(t, "field"), value.Draw(t, "value"))
	case "in":
		var values []any
		for _, v := range rapid.SliceOfN(value, 1, 3).Draw(t, "values") {
			values = append(values, v)
		}
		return searchfilter.In(field.Draw(t, "field"), values...)
	case "and":
		return searchfilter.And(operands()...)
	case "or":
		return searchfilter.Or(operands()...)
	default:
		return searchfilter.Not(generatedFilter(t, depth-1))
	}
}

// holds is what expr means, read straight off its definition.
func holds(expr *searchfilter.Expression, record map[string]any) bool {
	operandHolds := func(operand *searchfilter.Expression) bool { return holds(operand, record) }

	switch expr.Op {
	case searchfilter.OpAnd:
		return !slices.ContainsFunc(expr.Operands, func(e *searchfilter.Expression) bool { return !operandHolds(e) })
	case searchfilter.OpOr:
		return slices.ContainsFunc(expr.Operands, operandHolds)
	case searchfilter.OpNot:
		return !operandHolds(expr.Operands[0])
	default:
		value, ok := record[expr.Field]
		return ok && slices.Contains(expr.Values, value)
	}
}

func TestProperty_Filter_RewritePreservesMeaning(t *testing.T) {
	t.Parallel()

	rapid.Check(t, func(t *rapid.T) {
		filter := generatedFilter(t, 3)
		expr, err := filter.Expression()
		must.NoError(t, err)

		rendered, err := renderFilter(filter)
		if err != nil {
			// The only refusal this vocabulary can meet is the limit on size.
			must.ErrorIs(t, err, searchfilter.ErrUnsupportedFilter)
			t.Skip("too large for algolia")
		}

		record := map[string]any{}
		for _, field := range []string{"f", "g", "h"} {
			if value := rapid.SampledFrom([]string{"", "a", "b", `") OR f:"a`}).Draw(t, "record "+field); value != "" {
				record[field] = value
			}
		}

		got, err := matchesFilters(rendered, record)
		must.NoError(t, err, must.Sprint(rendered))
		test.EqOp(t, holds(expr, record), got, test.Sprint(rendered))
	})
}
