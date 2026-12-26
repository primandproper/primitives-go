/*
Package algolia provides an interface-compatible wrapper around the algolia indexer

# Filtering

SearchRequest.Filter is rendered to Algolia's filters parameter, which asks some
things of the index and the caller.

Every string or boolean field filtered on has to be listed in the index's
attributesForFaceting setting, as filterOnly(tenant_id) for instance. This package
does not manage index settings and cannot tell that one is missing.

Algolia compares facet values without regard to case, so Eq("tenant_id", "Acme")
also matches documents of a tenant "acme". A field that scopes a search needs
values that differ by more than case.

Algolia also documents that a boolean filter matches the string of the same name, so
Eq("active", true) matches documents whose active is "true".

Not of a number is sent as NOT field = 1. Algolia's documentation does not say that
NOT applies to a numeric comparison, nor that it keeps documents without the field,
and this package has not been checked against the real service. Verify it against
your index before relying on it to exclude documents.

Some filters are refused with searchfilter.ErrUnsupportedFilter:

  - an Or, or an In, whose alternatives mix numbers with strings or booleans
  - one that needs more than 1,000 conditions once rewritten as an AND of ORs,
    which is the only shape Algolia takes
  - a string that is empty, starts with a hyphen or contains a backslash, none of
    which Algolia documents how to write
  - an integer beyond ±2^53, which Algolia cannot hold exactly
*/
package algolia
