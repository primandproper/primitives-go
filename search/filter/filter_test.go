package searchfilter

import (
	"math"
	"testing"
	"time"

	"github.com/shoenig/test"
	"github.com/shoenig/test/must"
)

type tenantID string

func TestFilter_Expression(T *testing.T) {
	T.Parallel()

	T.Run("keeps the shape it was built in", func(t *testing.T) {
		t.Parallel()

		expr, err := And(Eq("tenant_id", "a"), Or(In("count", 1, 2), Not(Eq("active", true)))).Expression()
		must.NoError(t, err)

		test.Eq(t, &Expression{Op: OpAnd, Operands: []*Expression{
			{Op: OpMatch, Field: "tenant_id", Values: []any{"a"}},
			{Op: OpOr, Operands: []*Expression{
				{Op: OpMatch, Field: "count", Values: []any{int64(1), int64(2)}},
				{Op: OpNot, Operands: []*Expression{{Op: OpMatch, Field: "active", Values: []any{true}}}},
			}},
		}}, expr)
	})

	T.Run("reduces values to four types", func(t *testing.T) {
		t.Parallel()

		for _, tc := range []struct {
			in, want any
		}{
			{in: "s", want: "s"},
			{in: "", want: ""},
			{in: tenantID("a"), want: "a"},
			{in: true, want: true},
			{in: int8(-3), want: int64(-3)},
			{in: uint32(3), want: int64(3)},
			{in: int64(math.MaxInt64), want: int64(math.MaxInt64)},
			{in: time.Second, want: int64(time.Second)},
			{in: 2.0, want: int64(2)},
			{in: 2.5, want: 2.5},
			{in: float32(0.1), want: 0.1},
			{in: 1e300, want: 1e300},
		} {
			expr, err := Eq("f", tc.in).Expression()
			must.NoError(t, err)
			test.Eq(t, []any{tc.want}, expr.Values)
		}
	})

	T.Run("is not changed by its caller's slices", func(t *testing.T) {
		t.Parallel()

		values, filters := []any{"a", "b"}, []Filter{Eq("f", "a")}
		in, and, or := In("f", values...), And(filters...), Or(filters...)
		values[0], filters[0] = "z", Eq("f", "z")

		expr, err := in.Expression()
		must.NoError(t, err)
		test.Eq(t, []any{"a", "b"}, expr.Values)

		for _, f := range []Filter{and, or} {
			expr, err = f.Expression()
			must.NoError(t, err)
			test.Eq(t, []any{"a"}, expr.Operands[0].Values)
		}
	})
}

func TestFilter_Expression_Refusals(T *testing.T) {
	T.Parallel()

	for name, f := range map[string]Filter{
		"empty field":             Eq("", "a"),
		"field with a quote":      Eq("a'b", "a"),
		"field with a space":      Eq("a b", "a"),
		"field with a dot":        Eq("a.b", "a"),
		"field with a digit lead": Eq("1a", "a"),
		"field outside ASCII":     Eq("é", "a"),
		"nil value":               Eq("f", nil),
		"slice value":             Eq("f", []string{"a"}),
		"pointer value":           Eq("f", new("a")),
		"NaN":                     Eq("f", math.NaN()),
		"infinity":                Eq("f", math.Inf(1)),
		"overflowing unsigned":    Eq("f", uint64(math.MaxUint64)),
		"invalid UTF-8":           Eq("f", "\xff"),
		"NUL":                     Eq("f", "a\x00"),
		"one bad value of many":   In("f", "a", nil),
		"In of nothing":           In("f"),
		"And of nothing":          And(),
		"Or of nothing":           Or(),
		"zero":                    {},
		"Not of zero":             Not(Filter{}),
		"zero inside And":         And(Eq("f", "a"), Filter{}),
		"zero inside Or":          Or(Filter{}, Eq("f", "a")),
		"bad field, nested":       Not(And(Eq("f", "a"), Eq("a'b", "a"))),
	} {
		T.Run(name, func(t *testing.T) {
			t.Parallel()

			expr, err := f.Expression()
			test.ErrorIs(t, err, ErrInvalidFilter)
			test.Nil(t, expr)
		})
	}

	T.Run("the error does not repeat the value", func(t *testing.T) {
		t.Parallel()

		_, err := Eq("f", []string{"secret"}).Expression()
		must.Error(t, err)
		test.StrNotContains(t, err.Error(), "secret")
	})
}

func TestFilter_IsZero(T *testing.T) {
	T.Parallel()

	test.True(T, Filter{}.IsZero())
	test.False(T, Eq("f", "a").IsZero())
	// Empty is not absent: it is refused rather than ignored.
	test.False(T, And().IsZero())
}
