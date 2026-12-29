package nullable_test

import (
	"database/sql"
	"errors"
	"fmt"
	"strconv"

	"github.com/primandproper/primitives-go/v3/database/nullable"
)

// A row mapper converts every column in one struct literal, and reports whatever
// failed alongside the result.
func ExampleConversions() {
	type stepRow struct {
		MinTemp sql.NullString
		Order   sql.NullInt32
	}

	type Step struct {
		MinTemp *float32
		Order   *uint16
	}

	stepFromRow := func(row stepRow) (*Step, error) {
		var c nullable.Conversions

		step := &Step{
			MinTemp: c.Value(nullable.Float32PointerFromNullString(row.MinTemp)),
			Order:   c.Value(nullable.Uint16PointerFromNullInt32(row.Order)),
		}

		return step, c.Err()
	}

	step, err := stepFromRow(stepRow{
		MinTemp: sql.NullString{String: "62.5", Valid: true},
		Order:   sql.NullInt32{Int32: 3, Valid: true},
	})
	if err != nil {
		fmt.Println(err)
		return
	}

	fmt.Println(*step.MinTemp, *step.Order)

	_, err = stepFromRow(stepRow{
		MinTemp: sql.NullString{String: "warm", Valid: true},
		Order:   sql.NullInt32{Int32: -1, Valid: true},
	})
	fmt.Println(err)
	fmt.Println(errors.Is(err, strconv.ErrRange))

	// Output:
	// 62.5 3
	// parsing float32: strconv.ParseFloat: parsing "warm": invalid syntax
	// converting -1 to uint16: value out of range
	// true
}
