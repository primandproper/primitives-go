package elasticsearch

import (
	"context"
	"encoding/json"
	"io"
	"maps"
	"math"
	"slices"
	"strconv"
	"unicode/utf16"

	platformerrors "github.com/primandproper/primitives-go/v3/errors"
	searchfilter "github.com/primandproper/primitives-go/v3/search/filter"

	"github.com/elastic/go-elasticsearch/v8/esapi"
)

type (
	// fieldMapping is how one index holds one field.
	fieldMapping struct {
		Fields      map[string]fieldMapping `json:"fields"`
		Type        string                  `json:"type"`
		Normalizer  string                  `json:"normalizer"`
		IgnoreAbove int                     `json:"ignore_above"`
	}

	// fieldMappings is every distinct mapping of each field, by name. There is
	// usually one; an alias over several indices can have more, and a field no
	// document has had yet has none.
	fieldMappings map[string][]fieldMapping

	// fieldMappingResponse is the get-field-mapping response, keyed by index.
	fieldMappingResponse map[string]struct {
		Mappings map[string]struct {
			Mapping map[string]fieldMapping `json:"mapping"`
		} `json:"mappings"`
	}
)

// boolClause is the key of the query that combines others.
const boolClause = "bool"

const (
	// maxFloatInteger and maxDoubleInteger are where a float and a double stop
	// telling integers apart. Each is itself out of bounds: the type holds it, but
	// also rounds the next integer to it.
	maxFloatInteger  = 1 << 24
	maxDoubleInteger = 1 << 53
)

// filteredFields returns the name of every field expr compares.
func filteredFields(expr *searchfilter.Expression) []string {
	if expr.Op == searchfilter.OpMatch {
		return []string{expr.Field}
	}

	var fields []string
	for _, operand := range expr.Operands {
		fields = append(fields, filteredFields(operand)...)
	}
	slices.Sort(fields)

	return slices.Compact(fields)
}

// readFieldMappings asks the index how it holds the fields expr compares. The
// response is returned undecoded, so that an error from here is always the
// cluster's.
//
// It is asked for every filtered search and not cached: the index may be an alias,
// and swapping what an alias points at is how a mapping is changed without
// downtime. A stale answer would compare against a field that is not there, which
// matches nothing, and which negated matches everything.
func (sm *IndexManager[T]) readFieldMappings(ctx context.Context, expr *searchfilter.Expression) ([]byte, error) {
	res, err := esapi.IndicesGetFieldMappingRequest{
		Index:  []string{sm.indexName},
		Fields: filteredFields(expr),
	}.Do(ctx, sm.esClient)
	if err != nil {
		return nil, err
	}
	defer func() {
		if closeErr := res.Body.Close(); closeErr != nil {
			sm.o11y.Logger().Error("closing field mapping response body", closeErr)
		}
	}()

	if res.IsError() {
		return nil, decodeErrorBody(res.Body, res.Status())
	}

	return io.ReadAll(res.Body)
}

// renderFilter renders expr as an Elasticsearch query clause, given what
// readFieldMappings returned for it.
func renderFilter(expr *searchfilter.Expression, rawMappings []byte) (map[string]any, error) {
	var decoded fieldMappingResponse
	if err := json.Unmarshal(rawMappings, &decoded); err != nil {
		return nil, platformerrors.Wrap(err, "decoding field mappings")
	}

	mappings := fieldMappings{}
	for _, index := range decoded {
		for field, entry := range index.Mappings {
			// Keyed by the last segment of the field's name, which for a field
			// without a path is the name.
			if mapping, ok := entry.Mapping[field]; ok {
				mappings[field] = append(mappings[field], mapping)
			}
		}
	}

	return mappings.render(expr)
}

// render renders expr as one Elasticsearch query clause.
func (m fieldMappings) render(expr *searchfilter.Expression) (map[string]any, error) {
	if expr.Op == searchfilter.OpMatch {
		return m.renderMatch(expr)
	}

	operands := make([]any, 0, len(expr.Operands))
	for _, operand := range expr.Operands {
		rendered, err := m.render(operand)
		if err != nil {
			return nil, err
		}
		operands = append(operands, rendered)
	}

	switch expr.Op {
	case searchfilter.OpAnd:
		return map[string]any{boolClause: map[string]any{"filter": operands}}, nil
	case searchfilter.OpOr:
		// Stated rather than left to the default, which is zero as soon as the
		// clause gains a sibling.
		return map[string]any{boolClause: map[string]any{"should": operands, "minimum_should_match": 1}}, nil
	case searchfilter.OpNot:
		return map[string]any{boolClause: map[string]any{"must_not": operands}}, nil
	default:
		return nil, platformerrors.Wrapf(searchfilter.ErrUnsupportedFilter, "operation %d", expr.Op)
	}
}

func (m fieldMappings) renderMatch(expr *searchfilter.Expression) (map[string]any, error) {
	// An unmapped field is taken to be one no document has, so its own name matches
	// nothing. That is wrong for an index whose mapping ignores unknown fields, but
	// the two cannot be told apart here; the package documentation covers it.
	path := expr.Field

	mappings := m[expr.Field]
	for n := range mappings {
		mapping := &mappings[n]

		suffix, ok := mapping.exactPath(expr.Values)
		if !ok {
			return nil, platformerrors.Wrapf(searchfilter.ErrUnsupportedFilter,
				"field %q is mapped as %q, which cannot be compared exactly with what it was given", expr.Field, mapping.Type)
		}

		candidate := expr.Field + suffix
		if n > 0 && path != candidate {
			return nil, platformerrors.Wrapf(searchfilter.ErrUnsupportedFilter,
				"field %q is mapped differently by the indices behind this name", expr.Field)
		}
		path = candidate
	}

	return map[string]any{"terms": map[string]any{path: expr.Values}}, nil
}

// exactPath returns what to append to the field's name to compare it exactly with
// every one of values, and false if the mapping has nothing to compare them with.
func (f *fieldMapping) exactPath(values []any) (suffix string, ok bool) {
	if f.holdsExactly(values) {
		return "", true
	}

	for _, name := range slices.Sorted(maps.Keys(f.Fields)) {
		if sub := f.Fields[name]; sub.holdsExactly(values) {
			return "." + name, true
		}
	}

	return "", false
}

// holdsExactly reports whether the field indexes every one of values, whole and
// unaltered.
func (f *fieldMapping) holdsExactly(values []any) bool {
	for _, value := range values {
		var held bool

		switch v := value.(type) {
		case string:
			// A normalizer alters a string, and one past ignore_above is not indexed
			// at all. Elasticsearch counts as Java does, in UTF-16 code units.
			held = (f.Type == "keyword" || f.Type == "constant_keyword") && f.Normalizer == "" &&
				(f.IgnoreAbove == 0 || len(utf16.Encode([]rune(v))) <= f.IgnoreAbove)
		case bool:
			held = f.Type == "boolean"
		default:
			held = f.holdsNumber(v)
		}

		if !held {
			return false
		}
	}

	return true
}

// holdsNumber reports whether the field can be compared with value, an int64 or a
// float64, without rounding it. Elasticsearch rounds what it indexes to fit the
// type and says nothing, so a value the type cannot hold matches either nothing or
// a neighbor's documents.
//
// half_float and scaled_float are left out because rounding is what they are for.
func (f *fieldMapping) holdsNumber(value any) bool {
	switch f.Type {
	case "long", "integer", "short", "byte", "unsigned_long":
		// These drop the fraction of what they index. A float64 here has a fraction
		// or is past 2^53, because searchfilter makes an int64 of any other.
		_, isInteger := value.(int64)
		return isInteger
	case "double":
		i, isInteger := value.(int64)
		return !isInteger || (i > -maxDoubleInteger && i < maxDoubleInteger)
	case "float":
		switch v := value.(type) {
		case int64:
			return v > -maxFloatInteger && v < maxFloatInteger
		case float64:
			return math.Abs(v) < maxFloatInteger && isFloat32Decimal(v)
		}
	}

	return false
}

// isFloat32Decimal reports whether v is the shortest decimal of some float32, as
// 2.1 is and 2.10000001 is not. Being a float32 exactly would be too much to ask:
// 2.1 is not one.
func isFloat32Decimal(v float64) bool {
	shortest, err := strconv.ParseFloat(strconv.FormatFloat(v, 'g', -1, 32), 64)

	return err == nil && shortest == v
}
