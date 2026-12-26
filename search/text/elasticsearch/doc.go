/*
Package elasticsearch provides an interface-compatible wrapper around the elasticsearch indexer

# Filtering

SearchRequest.Filter is rendered to a bool filter. A filtered search first reads the
mapping of the fields it names, because whether a string can be compared exactly
depends on it: the default dynamic mapping analyzes a string field into words and
keeps the exact value in a keyword subfield, while an index with its own mapping may
have made the field itself a keyword. The filter uses whichever exists.

A field with neither is refused with searchfilter.ErrUnsupportedFilter, since a
comparison against analyzed words would match other tenants' documents. So is a value
whose type the field is not mapped as, and a string longer than the mapping's
ignore_above, which Elasticsearch did not index.

Every filtered field has to be mapped. A field with no mapping is taken to be one no
document has. In an index with "dynamic": false, documents can have it anyway, and
Not of a filter on it returns the documents it should have excluded.

A number is refused if the field's type would round it: a fraction against an integer
type, an integer of 2^24 or more in magnitude against a float (2^53 for a double), a
fraction with more digits than a float keeps, and anything against a half_float or a
scaled_float.

What the mapping cannot show is that the indexed documents were rounded. Map a field
that can hold a fraction as a double, explicitly, before indexing into it. Dynamic
mapping takes the type from the first document: Go encodes float64(2) as 2, which
makes the field a long, and a later 2.5 is then indexed as 2 and matches Eq(field, 2).
If the first value has a fraction the field is a float, where documents whose values
differ only past its precision match the same filter.
*/
package elasticsearch
