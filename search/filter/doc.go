/*
Package searchfilter is the typed filter that search/text and search/vector
requests share. A caller says which documents a search may return, and each
backend renders that in its own language, with every value bound or encoded
rather than spliced into a query string.

	req := vectorsearch.QueryRequest{
		Embedding: embedding,
		TopK:      10,
		Filter: searchfilter.And(
			searchfilter.Eq("tenant_id", tenantID),
			searchfilter.Not(searchfilter.In("status", "archived", "deleted")),
		),
	}

# What a filter means

A field is a top-level key of the indexed document, or of a vector's metadata, as
it is spelled in JSON. A value is a string, a boolean or a number, or a named
type whose underlying type is one of those, which is compared as its underlying
value.

  - Eq holds when the field equals the value, or is an array with an element that
    does.
  - In holds when Eq would for any of its values.
  - And, Or and Not combine filters. Not holds wherever its operand does not, and
    that includes documents that have no such field.

Comparisons are exact and typed: the string "5" is not the number 5. Two backends
qualify that, and their package documentation says how. Algolia compares strings
without regard to case, which matters for a tenant ID. Elasticsearch compares
numbers as it indexed them, which is rounded unless the field's mapping is wide
enough.

# What is refused

The constructors return no error, so that filters nest. A filter that is not
well-formed is refused with [ErrInvalidFilter] by the search it is given to,
before anything is sent: a field name outside [A-Za-z_][A-Za-z0-9_]*, a value of
some other type, or In, And or Or with nothing in it. The last is an error
because it has no safe reading. A scoping filter built from an empty list should
not quietly become no filter at all.

A well-formed filter that a backend cannot express is refused with
[ErrUnsupportedFilter]. No backend drops a filter, or part of one.
*/
package searchfilter
