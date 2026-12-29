/*
Package nullable converts between Go values and the database/sql Null types.

It imports nothing outside the standard library, which is the reason it is a
package of its own: filtering needs these conversions, and observability/tracing
imports filtering, so reaching them through database made every instrumented
package in the module depend on database.

A conversion that can lose the value it was given returns an error instead: one
matching strconv.ErrRange when the value does not fit the target type, and
strconv.ErrSyntax when a string is not a number. A NULL is never an error.

Conversions collects those errors, so that a converter can be called inside a
struct literal:

	var c nullable.Conversions

	step := &Step{
		MinTemp: c.Value(nullable.Float32PointerFromNullString(row.MinTemp)),
		Order:   c.Value(nullable.Uint16PointerFromNullInt32(row.Order)),
	}

	return step, c.Err()

Err must be checked before the value is used, and a Conversions is not safe for
concurrent use.
*/
package nullable
