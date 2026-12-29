package nullable

import (
	"errors"
)

// Conversions collects the errors of conversions made inside one expression, such
// as a struct literal, where a call returning an error cannot otherwise go. The
// zero value is ready to use.
//
// A caller must check Err before using any value that came through Value: a failed
// conversion yields its converter's zero value, which for a pointer is the same
// nil a NULL gives.
//
// Use one Conversions per row, since it never forgets an error. It is not safe
// for concurrent use.
type Conversions struct {
	errs []error
}

// Value returns v, and keeps err for Err to report. It takes a converter's two
// results directly: c.Value(Float32PointerFromNullString(s)).
func (c *Conversions) Value[T any](v T, err error) T {
	if err != nil {
		c.errs = append(c.errs, err)
	}

	return v
}

// Err returns every error kept so far, joined, or nil.
func (c *Conversions) Err() error {
	return errors.Join(c.errs...)
}
