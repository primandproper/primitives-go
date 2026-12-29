package nullable

import (
	"database/sql"
	"fmt"
	"math"
	"strconv"
	"time"
)

// outOfRange reports a value the target type cannot hold.
func outOfRange[T int32 | int64 | uint32](value T, target string) error {
	return fmt.Errorf("converting %d to %s: %w", value, target, strconv.ErrRange)
}

func TimeFromNullTime(nt sql.NullTime) time.Time {
	if nt.Valid {
		return nt.Time
	}

	return time.Time{}
}

func TimePointerFromNullTime(nt sql.NullTime) *time.Time {
	if nt.Valid {
		return &nt.Time
	}

	return nil
}

func StringPointerFromNullString(nt sql.NullString) *string {
	if nt.Valid {
		return &nt.String
	}

	return nil
}

func StringFromNullString(nt sql.NullString) string {
	if nt.Valid {
		return nt.String
	}

	return ""
}

func NullStringFromString(s string) sql.NullString {
	return sql.NullString{String: s, Valid: true}
}

func NullStringFromStringPointer(s *string) sql.NullString {
	if s == nil {
		return sql.NullString{}
	}

	return sql.NullString{String: *s, Valid: true}
}

func NullTimeFromTime(t time.Time) sql.NullTime {
	return sql.NullTime{Time: t, Valid: true}
}

func NullTimeFromTimePointer(t *time.Time) sql.NullTime {
	if t == nil {
		return sql.NullTime{}
	}

	return sql.NullTime{Time: *t, Valid: true}
}

func NullInt32FromUint8Pointer(i *uint8) sql.NullInt32 {
	if i == nil {
		return sql.NullInt32{}
	}

	return sql.NullInt32{Int32: int32(*i), Valid: true}
}

func NullInt32FromUint16Pointer(i *uint16) sql.NullInt32 {
	if i == nil {
		return sql.NullInt32{}
	}

	return sql.NullInt32{Int32: int32(*i), Valid: true}
}

func NullInt32FromUint16(i uint16) sql.NullInt32 {
	return sql.NullInt32{Int32: int32(i), Valid: true}
}

func NullBoolFromBool(b bool) sql.NullBool {
	return sql.NullBool{Bool: b, Valid: true}
}

func NullBoolFromBoolPointer(b *bool) sql.NullBool {
	if b == nil {
		return sql.NullBool{Valid: false}
	}
	return sql.NullBool{Bool: *b, Valid: true}
}

func BoolFromNullBool(b sql.NullBool) bool {
	if b.Valid {
		return b.Bool
	}

	return false
}

func NullInt32FromInt32Pointer(i *int32) sql.NullInt32 {
	if i == nil {
		return sql.NullInt32{}
	}

	return sql.NullInt32{Int32: *i, Valid: true}
}

// NullInt32FromUint32Pointer errors on a value above math.MaxInt32.
func NullInt32FromUint32Pointer(i *uint32) (sql.NullInt32, error) {
	if i == nil {
		return sql.NullInt32{}, nil
	}

	if *i > math.MaxInt32 {
		return sql.NullInt32{}, outOfRange(*i, "int32")
	}

	return sql.NullInt32{Int32: int32(*i), Valid: true}, nil
}

func Int32PointerFromNullInt32(i sql.NullInt32) *int32 {
	if i.Valid {
		return &i.Int32
	}

	return nil
}

// Float32PointerFromNullString errors on a string that is not a number or does not
// fit a float32.
func Float32PointerFromNullString(f sql.NullString) (*float32, error) {
	if !f.Valid {
		return nil, nil //nolint:nilnil // a NULL converts to a nil pointer, which is a value and not a failure
	}

	parsedFloat, err := Float32FromString(f.String)
	if err != nil {
		return nil, err
	}

	return &parsedFloat, nil
}

// Float64PointerFromNullString errors on a string that is not a number or does not
// fit a float64.
func Float64PointerFromNullString(f sql.NullString) (*float64, error) {
	if !f.Valid {
		return nil, nil //nolint:nilnil // a NULL converts to a nil pointer, which is a value and not a failure
	}

	parsedFloat, err := strconv.ParseFloat(f.String, 64)
	if err != nil {
		return nil, fmt.Errorf("parsing float64: %w", err)
	}

	return &parsedFloat, nil
}

func StringFromFloat32(f float32) string {
	return strconv.FormatFloat(float64(f), 'f', -1, 32)
}

// Float32FromString errors on a string that is not a number or does not fit a
// float32.
func Float32FromString(s string) (float32, error) {
	parsedFloat, err := strconv.ParseFloat(s, 32)
	if err != nil {
		return 0, fmt.Errorf("parsing float32: %w", err)
	}

	return float32(parsedFloat), nil
}

// Float32FromNullString is 0 for a NULL, and otherwise errors as Float32FromString
// does.
func Float32FromNullString(s sql.NullString) (float32, error) {
	if s.Valid {
		return Float32FromString(s.String)
	}

	return 0, nil
}

func NullStringFromFloat32Pointer(f *float32) sql.NullString {
	if f == nil {
		return sql.NullString{}
	}

	return sql.NullString{String: StringFromFloat32(*f), Valid: true}
}

func NullStringFromFloat32(f float32) sql.NullString {
	return sql.NullString{String: StringFromFloat32(f), Valid: true}
}

func StringFromFloat64(f float64) string {
	return strconv.FormatFloat(f, 'f', -1, 64)
}

func NullStringFromFloat64Pointer(f *float64) sql.NullString {
	if f == nil {
		return sql.NullString{}
	}

	return sql.NullString{String: StringFromFloat64(*f), Valid: true}
}

func NullInt64FromUint32Pointer(f *uint32) sql.NullInt64 {
	if f == nil {
		return sql.NullInt64{}
	}

	return sql.NullInt64{Int64: int64(*f), Valid: true}
}

// Uint16PointerFromNullInt32 errors on a value that is negative or above math.MaxUint16.
func Uint16PointerFromNullInt32(f sql.NullInt32) (*uint16, error) {
	if !f.Valid {
		return nil, nil //nolint:nilnil // a NULL converts to a nil pointer, which is a value and not a failure
	}

	if f.Int32 < 0 || f.Int32 > math.MaxUint16 {
		return nil, outOfRange(f.Int32, "uint16")
	}

	return new(uint16(f.Int32)), nil
}

// Uint32PointerFromNullInt32 errors on a negative value.
func Uint32PointerFromNullInt32(f sql.NullInt32) (*uint32, error) {
	if !f.Valid {
		return nil, nil //nolint:nilnil // a NULL converts to a nil pointer, which is a value and not a failure
	}

	if f.Int32 < 0 {
		return nil, outOfRange(f.Int32, "uint32")
	}

	return new(uint32(f.Int32)), nil
}

// Uint32PointerFromNullInt64 errors on a value that is negative or above math.MaxUint32.
func Uint32PointerFromNullInt64(f sql.NullInt64) (*uint32, error) {
	if !f.Valid {
		return nil, nil //nolint:nilnil // a NULL converts to a nil pointer, which is a value and not a failure
	}

	if f.Int64 < 0 || f.Int64 > math.MaxUint32 {
		return nil, outOfRange(f.Int64, "uint32")
	}

	return new(uint32(f.Int64)), nil
}
