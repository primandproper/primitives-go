package searchfilter

import (
	"math"
	"reflect"
	"slices"
	"strconv"
	"strings"
	"unicode/utf8"

	"github.com/primandproper/primitives-go/v3/charset"
	platformerrors "github.com/primandproper/primitives-go/v3/errors"
)

var (
	// ErrInvalidFilter indicates a filter that means nothing on any backend: a bad
	// field name, a value of an unusable type, or a combination of no filters.
	ErrInvalidFilter = platformerrors.New("invalid search filter")

	// ErrUnsupportedFilter indicates a well-formed filter that the backend it was
	// given to cannot express.
	ErrUnsupportedFilter = platformerrors.New("search filter not supported by this backend")
)

// fieldName is deliberately narrower than what any backend accepts, so that one
// name means the same thing to all of them. A dot in particular is a path to some
// backends and a character to others.
var fieldName = charset.New(
	charset.ASCIIAlphanumeric.Union(charset.Bytes('_')),
	charset.WithFirst(charset.ASCIILetters.Union(charset.Bytes('_'))),
)

// Op says what an Expression does.
type Op int

const (
	// OpMatch holds when Field equals any of Values, or is an array with an
	// element that does.
	OpMatch Op = iota + 1
	// OpAnd holds when every one of Operands does.
	OpAnd
	// OpOr holds when any one of Operands does.
	OpOr
	// OpNot holds when its one operand does not.
	OpNot
)

type (
	// Filter restricts the documents a search may return. It is built only by Eq,
	// In, And, Or and Not, and is immutable. The zero value is no filter.
	Filter struct {
		// A pointer, so that the request structs holding a Filter stay comparable.
		node *node
	}

	node struct {
		field    string
		values   []any
		operands []Filter
		op       Op
	}

	// Expression is a validated filter, in the form a backend renders from. Callers
	// of a search have no use for it.
	Expression struct {
		// Field is set for OpMatch, and matches [A-Za-z_][A-Za-z0-9_]*.
		Field string
		// Values is set for OpMatch and is never empty. Each is a string, a bool, an
		// int64 or a finite float64. A number with an integral value is an int64
		// whenever it is within ±2^53, however the caller spelled it.
		Values []any
		// Operands is set for every other Op and is never empty. OpNot has exactly
		// one.
		Operands []*Expression
		Op       Op
	}
)

// Eq matches documents whose field equals value.
func Eq(field string, value any) Filter {
	return Filter{node: &node{op: OpMatch, field: field, values: []any{value}}}
}

// In matches documents whose field equals any of values.
func In(field string, values ...any) Filter {
	return Filter{node: &node{op: OpMatch, field: field, values: slices.Clone(values)}}
}

// And matches documents that every one of filters matches.
func And(filters ...Filter) Filter {
	return Filter{node: &node{op: OpAnd, operands: slices.Clone(filters)}}
}

// Or matches documents that any one of filters matches.
func Or(filters ...Filter) Filter {
	return Filter{node: &node{op: OpOr, operands: slices.Clone(filters)}}
}

// Not matches documents that f does not, including those without the field f is
// about.
func Not(f Filter) Filter {
	return Filter{node: &node{op: OpNot, operands: []Filter{f}}}
}

// IsZero reports whether f is the zero Filter, which restricts nothing.
func (f Filter) IsZero() bool {
	return f.node == nil
}

// Expression validates f and returns it in the form a backend renders from. It is
// for implementations of the search interfaces, not for their callers.
//
// The zero Filter is an error here, so a backend checks IsZero first. That is what
// makes a zero Filter nested inside another one an error too, where dropping it
// could widen the search.
func (f Filter) Expression() (*Expression, error) {
	if f.node == nil {
		return nil, platformerrors.Wrap(ErrInvalidFilter, "empty filter")
	}

	if f.node.op == OpMatch {
		return f.node.match()
	}

	if len(f.node.operands) == 0 {
		return nil, platformerrors.Wrap(ErrInvalidFilter, "no filters to combine")
	}

	out := &Expression{Op: f.node.op, Operands: make([]*Expression, 0, len(f.node.operands))}
	for _, operand := range f.node.operands {
		expr, err := operand.Expression()
		if err != nil {
			return nil, err
		}
		out.Operands = append(out.Operands, expr)
	}

	return out, nil
}

func (n *node) match() (*Expression, error) {
	if !fieldName.Valid(n.field) {
		return nil, platformerrors.Wrapf(ErrInvalidFilter, "field name %q must match [A-Za-z_][A-Za-z0-9_]*", n.field)
	}

	if len(n.values) == 0 {
		return nil, platformerrors.Wrapf(ErrInvalidFilter, "no values for field %q", n.field)
	}

	out := &Expression{Op: OpMatch, Field: n.field, Values: make([]any, 0, len(n.values))}
	for _, value := range n.values {
		normalized, err := normalize(value)
		if err != nil {
			return nil, platformerrors.Wrapf(err, "field %q", n.field)
		}
		out.Values = append(out.Values, normalized)
	}

	return out, nil
}

// normalize reduces value to one of the four types an Expression carries. The
// errors name the value's type and never the value, which may be a tenant's.
func normalize(value any) (any, error) {
	v := reflect.ValueOf(value)

	//nolint:exhaustive // every other kind is the default: not a filter value
	switch v.Kind() {
	case reflect.String:
		s := v.String()
		// Neither survives the trip: JSON encoding replaces invalid UTF-8, which
		// would compare against a different string, and Postgres refuses a NUL.
		if !utf8.ValidString(s) || strings.ContainsRune(s, 0) {
			return nil, platformerrors.Wrap(ErrInvalidFilter, "string value is not valid UTF-8 or contains a NUL")
		}
		return s, nil
	case reflect.Bool:
		return v.Bool(), nil
	case reflect.Int, reflect.Int8, reflect.Int16, reflect.Int32, reflect.Int64:
		return v.Int(), nil
	case reflect.Uint, reflect.Uint8, reflect.Uint16, reflect.Uint32, reflect.Uint64, reflect.Uintptr:
		u := v.Uint()
		if u > math.MaxInt64 {
			return nil, platformerrors.Wrap(ErrInvalidFilter, "unsigned value overflows int64")
		}
		return int64(u), nil
	case reflect.Float32:
		// Widened by way of its shortest decimal, because that is what a float32
		// was indexed as: float32(0.1) is 0.1 in JSON, not 0.10000000149011612.
		f, err := strconv.ParseFloat(strconv.FormatFloat(v.Float(), 'g', -1, 32), 64)
		if err != nil {
			return nil, platformerrors.Wrap(ErrInvalidFilter, "unusable float value")
		}
		return normalizeFloat(f)
	case reflect.Float64:
		return normalizeFloat(v.Float())
	default:
		return nil, platformerrors.Wrapf(ErrInvalidFilter, "value of type %T is not a string, boolean or number", value)
	}
}

// maxExactInteger is the largest magnitude at which every integer is a float64.
const maxExactInteger = 1 << 53

func normalizeFloat(f float64) (any, error) {
	if math.IsNaN(f) || math.IsInf(f, 0) {
		return nil, platformerrors.Wrap(ErrInvalidFilter, "float value is not finite")
	}

	if f == math.Trunc(f) && math.Abs(f) <= maxExactInteger {
		return int64(f), nil
	}

	return f, nil
}
