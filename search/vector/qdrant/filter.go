package qdrant

import (
	"strconv"
	"strings"

	"github.com/primandproper/primitives-go/v3/charset"
	platformerrors "github.com/primandproper/primitives-go/v3/errors"
	searchfilter "github.com/primandproper/primitives-go/v3/search/filter"
)

// payloadKey is where a condition names the payload field it is about.
const payloadKey = "key"

// maxFilterShapeBytes bounds what filterShape returns, since a filter can have any number
// of operands.
const maxFilterShapeBytes = 512

// filterShape describes expr for a span or a log line: its operators and fields, and how
// many values each field is compared with, but none of the values. An example is
// "and(tenant_id[1],not(kind[3]))".
func filterShape(expr *searchfilter.Expression) string {
	var b strings.Builder
	writeFilterShape(&b, expr)

	return charset.TruncateUTF8(b.String(), maxFilterShapeBytes)
}

func writeFilterShape(b *strings.Builder, expr *searchfilter.Expression) {
	switch expr.Op {
	case searchfilter.OpMatch:
		b.WriteString(expr.Field + "[" + strconv.Itoa(len(expr.Values)) + "]")
		return
	case searchfilter.OpAnd:
		b.WriteString("and(")
	case searchfilter.OpOr:
		b.WriteString("or(")
	case searchfilter.OpNot:
		b.WriteString("not(")
	}

	for n, operand := range expr.Operands {
		if n > 0 {
			b.WriteByte(',')
		}
		writeFilterShape(b, operand)
	}
	b.WriteByte(')')
}

// renderFilter renders expr as a qdrant filter object. See
// https://qdrant.tech/documentation/concepts/filtering/.
func renderFilter(expr *searchfilter.Expression) (map[string]any, error) {
	condition, err := renderCondition(expr)
	if err != nil {
		return nil, err
	}

	// A filter is a set of clauses, and a bare condition is not one.
	return map[string]any{"must": []any{condition}}, nil
}

// renderCondition renders one condition. A clause object is itself a condition, so
// the combinations nest without limit.
func renderCondition(expr *searchfilter.Expression) (map[string]any, error) {
	var clause string

	switch expr.Op {
	case searchfilter.OpMatch:
		return renderMatch(expr), nil
	case searchfilter.OpAnd:
		clause = "must"
	case searchfilter.OpOr:
		clause = "should"
	case searchfilter.OpNot:
		clause = "must_not"
	default:
		return nil, platformerrors.Wrapf(searchfilter.ErrUnsupportedFilter, "operation %d", expr.Op)
	}

	conditions := make([]any, 0, len(expr.Operands))
	for _, operand := range expr.Operands {
		condition, err := renderCondition(operand)
		if err != nil {
			return nil, err
		}
		conditions = append(conditions, condition)
	}

	return map[string]any{clause: conditions}, nil
}

func renderMatch(expr *searchfilter.Expression) map[string]any {
	conditions := make([]any, 0, len(expr.Values))
	allStrings, allIntegers := true, true

	for _, value := range expr.Values {
		_, isString := value.(string)
		_, isInteger := value.(int64)
		allStrings, allIntegers = allStrings && isString, allIntegers && isInteger

		conditions = append(conditions, equals(expr.Field, value))
	}

	switch {
	case len(conditions) == 1:
		return equals(expr.Field, expr.Values[0])
	case allStrings || allIntegers:
		// One index lookup per list rather than one condition per value, but only
		// for the two types qdrant takes a list of.
		return map[string]any{payloadKey: expr.Field, "match": map[string]any{"any": expr.Values}}
	default:
		return map[string]any{"should": conditions}
	}
}

func equals(field string, value any) map[string]any {
	// match takes no floats, so equality is a range with one number in it.
	if f, ok := value.(float64); ok {
		return map[string]any{payloadKey: field, "range": map[string]any{"gte": f, "lte": f}}
	}

	return map[string]any{payloadKey: field, "match": map[string]any{"value": value}}
}
