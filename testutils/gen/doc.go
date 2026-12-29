/*
Package gen holds pgregory.net/rapid generators for this module's own types, so
that each is written once and every property test that needs a tenancy.Scope, a
filtering.QueryFilter or an encryption keyset draws it from the same place.

A generator here produces every value a caller could legitimately hold, not the
handful an example test would pick. That is the point of having one: the bugs a
property test exists to find live in the values nobody wrote down, so a
generator that quietly avoids an awkward corner — the unset Scope, a page size
over the ceiling, a 255-byte key ID — is a generator that has stopped looking
there. Where a generator does narrow its output, its documentation says what it
leaves out and why.

Generators shrink toward the simplest value of their kind, so a failing case is
reported as the smallest input that still fails.
*/
package gen
