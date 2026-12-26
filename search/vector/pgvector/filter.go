package pgvector

import (
	"encoding/json"
	"fmt"
	"strconv"
	"strings"

	platformerrors "github.com/primandproper/primitives-go/v3/errors"
	searchfilter "github.com/primandproper/primitives-go/v3/search/filter"
	vectorsearch "github.com/primandproper/primitives-go/v3/search/vector"
)

// queryStatement builds the SELECT for req and the arguments it binds. Only
// identifiers quoted by this package are interpolated.
func (i *IndexManager[T]) queryStatement(req vectorsearch.QueryRequest) (stmt string, args []any, err error) {
	where, order := "", "distance"
	args = []any{encodeVector(req.Embedding), req.TopK}

	if !req.Filter.IsZero() {
		expr, exprErr := req.Filter.Expression()
		if exprErr != nil {
			return "", nil, exprErr
		}

		r := filterRenderer{column: i.quotedMetadataCol, args: args}
		predicate, renderErr := r.render(expr)
		if renderErr != nil {
			return "", nil, renderErr
		}

		where, args = " WHERE "+predicate, r.args
		// The addition is what keeps the planner off the HNSW index, which can
		// return a short page. See the package doc.
		order = fmt.Sprintf("(embedding %s $1::vector) + 0", i.distanceOperator)
	}

	return fmt.Sprintf(
		`SELECT id, %s, embedding %s $1::vector AS distance FROM %s%s ORDER BY %s ASC LIMIT $2`,
		i.quotedMetadataCol, i.distanceOperator, i.quotedIndex, where, order,
	), args, nil
}

// filterRenderer renders a filter to a predicate, collecting what it binds.
type filterRenderer struct {
	column string
	args   []any
}

// bind adds an argument and returns its placeholder.
func (r *filterRenderer) bind(arg any) string {
	r.args = append(r.args, arg)
	return "$" + strconv.Itoa(len(r.args))
}

func (r *filterRenderer) render(expr *searchfilter.Expression) (string, error) {
	var joiner string

	switch expr.Op {
	case searchfilter.OpMatch:
		return r.renderMatch(expr)
	case searchfilter.OpNot:
		operand, err := r.render(expr.Operands[0])
		if err != nil {
			return "", err
		}
		// Comparing a field the row lacks is NULL, and NOT NULL is NULL too, so
		// without the COALESCE a negated filter would drop the rows it should keep.
		// Only here, because WHERE reads NULL as false anyway, and an index on the
		// field cannot serve a comparison wrapped in a function.
		return "NOT COALESCE(" + operand + ", false)", nil
	case searchfilter.OpAnd:
		joiner = " AND "
	case searchfilter.OpOr:
		joiner = " OR "
	default:
		return "", platformerrors.Wrapf(searchfilter.ErrUnsupportedFilter, "operation %d", expr.Op)
	}

	operands := make([]string, 0, len(expr.Operands))
	for _, operand := range expr.Operands {
		rendered, err := r.render(operand)
		if err != nil {
			return "", err
		}
		operands = append(operands, rendered)
	}

	return "(" + strings.Join(operands, joiner) + ")", nil
}

// renderMatch compares as jsonb rather than as ->> text, because containment is
// the comparison a filter means: typed, so "5" is not 5; numeric, so 5 is 5.0; and
// true of an array that has the value as an element.
func (r *filterRenderer) renderMatch(expr *searchfilter.Expression) (string, error) {
	values := make([]string, 0, len(expr.Values))
	for _, value := range expr.Values {
		encoded, err := json.Marshal(value)
		if err != nil {
			return "", platformerrors.Wrapf(err, "encoding filter value for field %q", expr.Field)
		}
		values = append(values, string(encoded))
	}

	field := r.bind(expr.Field)

	// The text casts pin each argument's type, which is otherwise the driver's to
	// guess from the operator.
	if len(values) == 1 {
		return fmt.Sprintf("((%s -> %s::text) @> %s::text::jsonb)", r.column, field, r.bind(values[0])), nil
	}

	return fmt.Sprintf("((%s -> %s::text) @> ANY(%s::text::jsonb[]))", r.column, field, r.bind(pgTextArray(values))), nil
}
