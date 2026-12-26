package algolia

import (
	"strconv"
	"strings"

	platformerrors "github.com/primandproper/primitives-go/v3/errors"
	searchfilter "github.com/primandproper/primitives-go/v3/search/filter"
)

const (
	// maxFilterConditions is Algolia's documented limit on combined filters.
	maxFilterConditions = 1000

	// maxExactInteger is the largest magnitude at which every integer survives being
	// held as a float64, which is how Algolia holds numbers.
	maxExactInteger = 1 << 53
)

type (
	// condition is one comparison, possibly negated.
	condition struct {
		text    string
		numeric bool
		negated bool
	}

	// clause is conditions joined by OR.
	clause []condition
)

// renderFilter renders f in the syntax of Algolia's filters parameter, which is
// narrower than the filter it is given: an AND of ORs of possibly negated
// comparisons, with no AND inside an OR and no NOT on a group. Every filter has an
// equivalent in that shape, so f is rewritten into it. See
// https://www.algolia.com/doc/api-reference/api-parameters/filters/.
func renderFilter(f searchfilter.Filter) (string, error) {
	expr, err := f.Expression()
	if err != nil {
		return "", err
	}

	clauses, err := toClauses(expr, false)
	if err != nil {
		return "", err
	}

	rendered := make([]string, 0, len(clauses))
	for _, c := range clauses {
		text, clauseErr := c.render()
		if clauseErr != nil {
			return "", clauseErr
		}
		rendered = append(rendered, text)
	}

	return strings.Join(rendered, " AND "), nil
}

func (c clause) render() (string, error) {
	conditions := make([]string, 0, len(c))
	for _, cond := range c {
		if cond.numeric != c[0].numeric {
			return "", platformerrors.Wrap(searchfilter.ErrUnsupportedFilter, "algolia cannot OR a numeric condition with one that is not")
		}

		if cond.negated {
			conditions = append(conditions, "NOT "+cond.text)
		} else {
			conditions = append(conditions, cond.text)
		}
	}

	if len(conditions) == 1 {
		return conditions[0], nil
	}

	return "(" + strings.Join(conditions, " OR ") + ")", nil
}

// toClauses rewrites expr, negated if asked, as clauses joined by AND. Negation is
// carried down to the comparisons, swapping AND for OR on the way.
func toClauses(expr *searchfilter.Expression, negated bool) ([]clause, error) {
	var (
		operands [][]clause
		conjoin  bool
	)

	switch expr.Op {
	case searchfilter.OpNot:
		return toClauses(expr.Operands[0], !negated)
	case searchfilter.OpMatch:
		for _, value := range expr.Values {
			cond, err := newCondition(expr.Field, value)
			if err != nil {
				return nil, err
			}
			cond.negated = negated
			operands = append(operands, []clause{{cond}})
		}
		conjoin = negated
	case searchfilter.OpAnd, searchfilter.OpOr:
		for _, operand := range expr.Operands {
			clauses, err := toClauses(operand, negated)
			if err != nil {
				return nil, err
			}
			operands = append(operands, clauses)
		}
		conjoin = (expr.Op == searchfilter.OpAnd) != negated
	default:
		return nil, platformerrors.Wrapf(searchfilter.ErrUnsupportedFilter, "operation %d", expr.Op)
	}

	out := operands[0]
	for _, next := range operands[1:] {
		if conjoin {
			out = append(out, next...)
		} else {
			// Checked before the product is built, because nested alternatives grow
			// it exponentially.
			if conditionCount(out)*len(next)+conditionCount(next)*len(out) > maxFilterConditions {
				return nil, errTooManyConditions()
			}
			out = distribute(out, next)
		}
	}

	if conditionCount(out) > maxFilterConditions {
		return nil, errTooManyConditions()
	}

	return out, nil
}

// distribute returns the clauses equivalent to a OR b.
func distribute(a, b []clause) []clause {
	out := make([]clause, 0, len(a)*len(b))
	for _, x := range a {
		for _, y := range b {
			joined := make(clause, 0, len(x)+len(y))
			out = append(out, append(append(joined, x...), y...))
		}
	}

	return out
}

func conditionCount(clauses []clause) int {
	total := 0
	for _, c := range clauses {
		total += len(c)
	}

	return total
}

func errTooManyConditions() error {
	return platformerrors.Wrapf(searchfilter.ErrUnsupportedFilter, "filter needs more than algolia's %d conditions", maxFilterConditions)
}

func newCondition(field string, value any) (condition, error) {
	// Index stores a document's id as its objectID, so that is where it is.
	if field == idKey {
		field = objectIDKey
	}

	switch v := value.(type) {
	case string:
		quoted, err := quote(v)
		if err != nil {
			return condition{}, platformerrors.Wrapf(err, "field %q", field)
		}
		return condition{text: field + ":" + quoted}, nil
	case bool:
		return condition{text: field + ":" + strconv.FormatBool(v)}, nil
	case int64:
		if v > maxExactInteger || v < -maxExactInteger {
			return condition{}, platformerrors.Wrapf(searchfilter.ErrUnsupportedFilter, "field %q: integer is beyond what algolia holds exactly", field)
		}
		return condition{numeric: true, text: field + " = " + strconv.FormatInt(v, 10)}, nil
	case float64:
		return condition{numeric: true, text: field + " = " + strconv.FormatFloat(v, 'f', -1, 64)}, nil
	default:
		return condition{}, platformerrors.Wrapf(searchfilter.ErrUnsupportedFilter, "field %q: value of type %T", field, value)
	}
}

// quote writes s as a quoted facet value, refusing the ones Algolia does not
// document how to write. A guess that is wrong about any of them does not fail: it
// matches the wrong documents. A backslash might swallow the closing quote, and a
// leading hyphen is how facetFilters spells negation.
func quote(s string) (string, error) {
	if s == "" || strings.HasPrefix(s, "-") || strings.Contains(s, `\`) {
		return "", platformerrors.Wrap(searchfilter.ErrUnsupportedFilter, "string is empty, starts with a hyphen or contains a backslash")
	}

	return `"` + strings.ReplaceAll(s, `"`, `\"`) + `"`, nil
}
