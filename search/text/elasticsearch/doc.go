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
*/
package elasticsearch
