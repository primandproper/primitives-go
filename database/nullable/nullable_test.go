package nullable

import (
	"database/sql"
	"fmt"
	"math"
	"strconv"
	"testing"
	"time"

	"github.com/shoenig/test"
	"github.com/shoenig/test/must"
)

func Test_timeFromNullTime(T *testing.T) {
	T.Parallel()

	T.Run("with valid time", func(t *testing.T) {
		t.Parallel()

		now := time.Now()
		nt := sql.NullTime{Time: now, Valid: true}

		test.EqOp(t, now, TimeFromNullTime(nt))
	})

	T.Run("with invalid time", func(t *testing.T) {
		t.Parallel()

		nt := sql.NullTime{Valid: false}

		test.True(t, TimeFromNullTime(nt).IsZero())
	})
}

func Test_timePointerFromNullTime(T *testing.T) {
	T.Parallel()

	T.Run("standard", func(t *testing.T) {
		t.Parallel()

		expected := time.Now()
		actual := TimePointerFromNullTime(sql.NullTime{Time: expected, Valid: true})

		test.EqOp(t, expected, *actual)
	})

	T.Run("with invalid value", func(t *testing.T) {
		t.Parallel()

		actual := TimePointerFromNullTime(sql.NullTime{Time: time.Now(), Valid: false})

		test.Nil(t, actual)
	})
}

func Test_stringPointerFromNullString(T *testing.T) {
	T.Parallel()

	T.Run("standard", func(t *testing.T) {
		t.Parallel()

		expected := t.Name()
		actual := StringPointerFromNullString(sql.NullString{String: expected, Valid: true})

		test.NotNil(t, actual)
		test.EqOp(t, expected, *actual)
	})

	T.Run("with invalid value", func(t *testing.T) {
		t.Parallel()

		actual := StringPointerFromNullString(sql.NullString{String: t.Name(), Valid: false})

		test.Nil(t, actual)
	})
}

func Test_stringFromNullString(T *testing.T) {
	T.Parallel()

	T.Run("standard", func(t *testing.T) {
		t.Parallel()

		input := sql.NullString{String: t.Name(), Valid: true}
		test.EqOp(t, input.String, StringFromNullString(input))
	})

	T.Run("with invalid value", func(t *testing.T) {
		t.Parallel()

		input := sql.NullString{}
		test.EqOp(t, "", StringFromNullString(input))
	})
}

func Test_nullStringFromString(T *testing.T) {
	T.Parallel()

	T.Run("standard", func(t *testing.T) {
		t.Parallel()

		expected := sql.NullString{String: t.Name(), Valid: true}
		test.EqOp(t, expected, NullStringFromString(t.Name()))
	})
}

func Test_nullStringFromStringPointer(T *testing.T) {
	T.Parallel()

	T.Run("standard", func(t *testing.T) {
		t.Parallel()

		expected := sql.NullString{String: t.Name(), Valid: true}
		test.EqOp(t, expected, NullStringFromStringPointer(new(t.Name())))
	})

	T.Run("with nil value", func(t *testing.T) {
		t.Parallel()

		expected := sql.NullString{String: ""}
		test.EqOp(t, expected, NullStringFromStringPointer(nil))
	})
}

func Test_nullTimeFromTime(T *testing.T) {
	T.Parallel()

	T.Run("standard", func(t *testing.T) {
		t.Parallel()

		exampleTime := time.Now()
		expected := sql.NullTime{Time: exampleTime, Valid: true}
		test.EqOp(t, expected, NullTimeFromTime(exampleTime))
	})
}

func Test_nullTimeFromTimePointer(T *testing.T) {
	T.Parallel()

	T.Run("standard", func(t *testing.T) {
		t.Parallel()

		exampleTime := time.Now()
		expected := sql.NullTime{Time: exampleTime, Valid: true}
		test.EqOp(t, expected, NullTimeFromTimePointer(new(exampleTime)))
	})

	T.Run("with nil value", func(t *testing.T) {
		t.Parallel()

		expected := sql.NullTime{}
		test.EqOp(t, expected, NullTimeFromTimePointer(nil))
	})
}

func Test_nullInt32FromUint8Pointer(T *testing.T) {
	T.Parallel()

	T.Run("standard", func(t *testing.T) {
		t.Parallel()

		expected := sql.NullInt32{Int32: 123, Valid: true}
		test.EqOp(t, expected, NullInt32FromUint8Pointer(new(uint8(expected.Int32))))
	})

	T.Run("with nil value", func(t *testing.T) {
		t.Parallel()

		expected := sql.NullInt32{}
		test.EqOp(t, expected, NullInt32FromUint8Pointer(nil))
	})
}

func Test_nullInt32FromUint16Pointer(T *testing.T) {
	T.Parallel()

	T.Run("standard", func(t *testing.T) {
		t.Parallel()

		expected := sql.NullInt32{Int32: 123, Valid: true}
		test.EqOp(t, expected, NullInt32FromUint16Pointer(new(uint16(expected.Int32))))
	})

	T.Run("with nil value", func(t *testing.T) {
		t.Parallel()

		expected := sql.NullInt32{}
		test.EqOp(t, expected, NullInt32FromUint16Pointer(nil))
	})
}

func Test_nullInt32FromUint16(T *testing.T) {
	T.Parallel()

	T.Run("standard", func(t *testing.T) {
		t.Parallel()

		expected := sql.NullInt32{Int32: 123, Valid: true}
		test.EqOp(t, expected, NullInt32FromUint16(uint16(expected.Int32)))
	})
}

func Test_nullBoolFromBool(T *testing.T) {
	T.Parallel()

	T.Run("standard", func(t *testing.T) {
		t.Parallel()

		expected := sql.NullBool{Bool: true, Valid: true}
		test.EqOp(t, expected, NullBoolFromBool(true))
	})
}

func Test_nullBoolFromBoolPointer(T *testing.T) {
	T.Parallel()

	T.Run("with non-nil pointer", func(t *testing.T) {
		t.Parallel()

		b := true
		result := NullBoolFromBoolPointer(&b)

		test.True(t, result.Valid)
		test.True(t, result.Bool)
	})

	T.Run("with nil pointer", func(t *testing.T) {
		t.Parallel()

		result := NullBoolFromBoolPointer(nil)

		test.False(t, result.Valid)
	})
}

func Test_boolFromNullBool(T *testing.T) {
	T.Parallel()

	T.Run("standard", func(t *testing.T) {
		t.Parallel()

		input := sql.NullBool{Bool: true, Valid: true}
		test.EqOp(t, input.Bool, BoolFromNullBool(input))
	})

	T.Run("with invalid value", func(t *testing.T) {
		t.Parallel()

		input := sql.NullBool{Bool: true, Valid: false}
		test.False(t, BoolFromNullBool(input))
	})
}

func Test_nullInt32FromInt32Pointer(T *testing.T) {
	T.Parallel()

	T.Run("standard", func(t *testing.T) {
		t.Parallel()

		expected := sql.NullInt32{Int32: 123, Valid: true}
		test.EqOp(t, expected, NullInt32FromInt32Pointer(new(expected.Int32)))
	})

	T.Run("with nil value", func(t *testing.T) {
		t.Parallel()

		expected := sql.NullInt32{}
		test.EqOp(t, expected, NullInt32FromInt32Pointer(nil))
	})
}

func Test_nullInt32FromUint32Pointer(T *testing.T) {
	T.Parallel()

	T.Run("standard", func(t *testing.T) {
		t.Parallel()

		expected := sql.NullInt32{Int32: 123, Valid: true}
		actual, err := NullInt32FromUint32Pointer(new(uint32(expected.Int32)))
		must.NoError(t, err)
		test.EqOp(t, expected, actual)
	})

	T.Run("with nil value", func(t *testing.T) {
		t.Parallel()

		expected := sql.NullInt32{}
		actual, err := NullInt32FromUint32Pointer(nil)
		must.NoError(t, err)
		test.EqOp(t, expected, actual)
	})
}

func Test_int32PointerFromNullInt32(T *testing.T) {
	T.Parallel()

	T.Run("standard", func(t *testing.T) {
		t.Parallel()

		input := sql.NullInt32{Int32: 123, Valid: true}
		test.Eq(t, new(input.Int32), Int32PointerFromNullInt32(input))
	})

	T.Run("with invalid value", func(t *testing.T) {
		t.Parallel()

		input := sql.NullInt32{Int32: 123, Valid: false}
		test.Nil(t, Int32PointerFromNullInt32(input))
	})
}

func Test_float32PointerFromNullString(T *testing.T) {
	T.Parallel()

	T.Run("standard", func(t *testing.T) {
		t.Parallel()

		input := sql.NullString{String: "1.23", Valid: true}
		actual, err := Float32PointerFromNullString(input)
		must.NoError(t, err)
		test.Eq(t, new(float32(1.23)), actual)
	})

	T.Run("with invalid value", func(t *testing.T) {
		t.Parallel()

		input := sql.NullString{String: "1.23", Valid: false}
		actual, err := Float32PointerFromNullString(input)
		must.NoError(t, err)
		test.Nil(t, actual)
	})
}

func Test_float64PointerFromNullString(T *testing.T) {
	T.Parallel()

	T.Run("standard", func(t *testing.T) {
		t.Parallel()

		input := sql.NullString{String: "1.23", Valid: true}
		actual, err := Float64PointerFromNullString(input)
		must.NoError(t, err)
		test.Eq(t, new(1.23), actual)
	})

	T.Run("with invalid value", func(t *testing.T) {
		t.Parallel()

		input := sql.NullString{String: "1.23", Valid: false}
		actual, err := Float64PointerFromNullString(input)
		must.NoError(t, err)
		test.Nil(t, actual)
	})
}

func Test_stringFromFloat32(T *testing.T) {
	T.Parallel()

	T.Run("standard", func(t *testing.T) {
		t.Parallel()

		value := float32(1.23)
		test.EqOp(t, "1.23", StringFromFloat32(value))
	})
}

func Test_float32FromString(T *testing.T) {
	T.Parallel()

	T.Run("standard", func(t *testing.T) {
		t.Parallel()

		actual, err := Float32FromString("1.23")
		must.NoError(t, err)
		test.EqOp(t, float32(1.23), actual)
	})

	T.Run("with invalid value", func(t *testing.T) {
		t.Parallel()

		actual, err := Float32FromString(t.Name())
		test.ErrorIs(t, err, strconv.ErrSyntax)
		test.Zero(t, actual)
	})
}

func Test_float32FromNullString(T *testing.T) {
	T.Parallel()

	T.Run("standard", func(t *testing.T) {
		t.Parallel()

		input := sql.NullString{String: "1.23", Valid: true}
		actual, err := Float32FromNullString(input)
		must.NoError(t, err)
		test.EqOp(t, float32(1.23), actual)
	})

	T.Run("with invalid value", func(t *testing.T) {
		t.Parallel()

		input := sql.NullString{String: "1.23", Valid: false}
		actual, err := Float32FromNullString(input)
		must.NoError(t, err)
		test.Zero(t, actual)
	})
}

func Test_nullStringFromFloat32Pointer(T *testing.T) {
	T.Parallel()

	T.Run("standard", func(t *testing.T) {
		t.Parallel()

		value := float32(1.23)
		expected := sql.NullString{String: fmt.Sprintf("%v", value), Valid: true}
		test.EqOp(t, expected, NullStringFromFloat32Pointer(new(value)))
	})

	T.Run("with nil value", func(t *testing.T) {
		t.Parallel()

		expected := sql.NullString{}
		test.EqOp(t, expected, NullStringFromFloat32Pointer(nil))
	})
}

func Test_nullStringFromFloat32(T *testing.T) {
	T.Parallel()

	T.Run("standard", func(t *testing.T) {
		t.Parallel()

		value := float32(1.23)
		expected := sql.NullString{String: fmt.Sprintf("%v", value), Valid: true}
		test.EqOp(t, expected, NullStringFromFloat32(value))
	})
}

func Test_stringFromFloat64(T *testing.T) {
	T.Parallel()

	T.Run("standard", func(t *testing.T) {
		t.Parallel()

		value := float64(1.23)
		test.EqOp(t, "1.23", StringFromFloat64(value))
	})
}

func Test_nullStringFromFloat64Pointer(T *testing.T) {
	T.Parallel()

	T.Run("standard", func(t *testing.T) {
		t.Parallel()

		value := float64(1.23)
		expected := sql.NullString{String: fmt.Sprintf("%v", value), Valid: true}
		test.EqOp(t, expected, NullStringFromFloat64Pointer(new(value)))
	})

	T.Run("with nil value", func(t *testing.T) {
		t.Parallel()

		expected := sql.NullString{}
		test.EqOp(t, expected, NullStringFromFloat64Pointer(nil))
	})
}

func Test_nullInt64FromUint32Pointer(T *testing.T) {
	T.Parallel()

	T.Run("standard", func(t *testing.T) {
		t.Parallel()

		expected := sql.NullInt64{Int64: 123, Valid: true}
		test.EqOp(t, expected, NullInt64FromUint32Pointer(new(uint32(expected.Int64))))
	})

	T.Run("with nil value", func(t *testing.T) {
		t.Parallel()

		expected := sql.NullInt64{}
		test.EqOp(t, expected, NullInt64FromUint32Pointer(nil))
	})
}

func Test_uint16PointerFromNullInt32(T *testing.T) {
	T.Parallel()

	T.Run("standard", func(t *testing.T) {
		t.Parallel()

		input := sql.NullInt32{Int32: 123, Valid: true}
		actual, err := Uint16PointerFromNullInt32(input)
		must.NoError(t, err)
		test.Eq(t, new(uint16(input.Int32)), actual)
	})

	T.Run("with invalid value", func(t *testing.T) {
		t.Parallel()

		input := sql.NullInt32{Int32: 123, Valid: false}
		actual, err := Uint16PointerFromNullInt32(input)
		must.NoError(t, err)
		test.Nil(t, actual)
	})
}

func Test_uint32PointerFromNullInt32(T *testing.T) {
	T.Parallel()

	T.Run("standard", func(t *testing.T) {
		t.Parallel()

		input := sql.NullInt32{Int32: 123, Valid: true}
		actual, err := Uint32PointerFromNullInt32(input)
		must.NoError(t, err)
		test.Eq(t, new(uint32(input.Int32)), actual)
	})

	T.Run("with invalid value", func(t *testing.T) {
		t.Parallel()

		input := sql.NullInt32{Int32: 123, Valid: false}
		actual, err := Uint32PointerFromNullInt32(input)
		must.NoError(t, err)
		test.Nil(t, actual)
	})
}

func Test_uint32PointerFromNullInt64(T *testing.T) {
	T.Parallel()

	T.Run("standard", func(t *testing.T) {
		t.Parallel()

		input := sql.NullInt64{Int64: 123, Valid: true}
		actual, err := Uint32PointerFromNullInt64(input)
		must.NoError(t, err)
		test.Eq(t, new(uint32(input.Int64)), actual)
	})

	T.Run("with invalid value", func(t *testing.T) {
		t.Parallel()

		input := sql.NullInt64{Int64: 123, Valid: false}
		actual, err := Uint32PointerFromNullInt64(input)
		must.NoError(t, err)
		test.Nil(t, actual)
	})
}

// TestNarrowingBoundaries holds each narrowing conversion to the last value that
// fits and the first that does not, on both sides where there are two.
func TestNarrowingBoundaries(T *testing.T) {
	T.Parallel()

	T.Run("NullInt32FromUint32Pointer", func(t *testing.T) {
		t.Parallel()

		got, err := NullInt32FromUint32Pointer(new(uint32(math.MaxInt32)))
		must.NoError(t, err)
		test.EqOp(t, sql.NullInt32{Int32: math.MaxInt32, Valid: true}, got)

		got, err = NullInt32FromUint32Pointer(new(uint32(math.MaxInt32 + 1)))
		test.ErrorIs(t, err, strconv.ErrRange)
		test.EqOp(t, sql.NullInt32{}, got)
	})

	T.Run("Uint16PointerFromNullInt32", func(t *testing.T) {
		t.Parallel()

		for _, fits := range []int32{0, math.MaxUint16} {
			got, err := Uint16PointerFromNullInt32(sql.NullInt32{Int32: fits, Valid: true})
			must.NoError(t, err)
			test.Eq(t, new(uint16(fits)), got)
		}

		for _, outside := range []int32{-1, math.MaxUint16 + 1} {
			got, err := Uint16PointerFromNullInt32(sql.NullInt32{Int32: outside, Valid: true})
			test.ErrorIs(t, err, strconv.ErrRange)
			test.Nil(t, got)
		}
	})

	T.Run("Uint32PointerFromNullInt32", func(t *testing.T) {
		t.Parallel()

		for _, fits := range []int32{0, math.MaxInt32} {
			got, err := Uint32PointerFromNullInt32(sql.NullInt32{Int32: fits, Valid: true})
			must.NoError(t, err)
			test.Eq(t, new(uint32(fits)), got)
		}

		got, err := Uint32PointerFromNullInt32(sql.NullInt32{Int32: -1, Valid: true})
		test.ErrorIs(t, err, strconv.ErrRange)
		test.Nil(t, got)
	})

	T.Run("Uint32PointerFromNullInt64", func(t *testing.T) {
		t.Parallel()

		for _, fits := range []int64{0, math.MaxUint32} {
			got, err := Uint32PointerFromNullInt64(sql.NullInt64{Int64: fits, Valid: true})
			must.NoError(t, err)
			test.Eq(t, new(uint32(fits)), got)
		}

		for _, outside := range []int64{-1, math.MaxUint32 + 1} {
			got, err := Uint32PointerFromNullInt64(sql.NullInt64{Int64: outside, Valid: true})
			test.ErrorIs(t, err, strconv.ErrRange)
			test.Nil(t, got)
		}
	})

	T.Run("Float32FromString", func(t *testing.T) {
		t.Parallel()

		got, err := Float32FromString(StringFromFloat32(math.MaxFloat32))
		must.NoError(t, err)
		test.EqOp(t, float32(math.MaxFloat32), got)

		// A float64 holds this and a float32 does not.
		got, err = Float32FromString("3.5e38")
		test.ErrorIs(t, err, strconv.ErrRange)
		test.Zero(t, got)
	})

	T.Run("the NullString float conversions", func(t *testing.T) {
		t.Parallel()

		for input, want := range map[string]error{"1e400": strconv.ErrRange, "nope": strconv.ErrSyntax} {
			ns := sql.NullString{String: input, Valid: true}

			f32, err := Float32FromNullString(ns)
			test.ErrorIs(t, err, want)
			test.Zero(t, f32)

			p32, err := Float32PointerFromNullString(ns)
			test.ErrorIs(t, err, want)
			test.Nil(t, p32)

			p64, err := Float64PointerFromNullString(ns)
			test.ErrorIs(t, err, want)
			test.Nil(t, p64)
		}
	})
}

// CoerceTime is where the three drivers disagree, so it is worth pinning
// directly rather than only through the store paths that happen to call it.
//
// pgx and go-sql-driver hand back a time.Time; modernc's SQLite driver stores a
// bound time.Time as Go's own String() rendering, and an aggregate over such a
// column loses the declared DATETIME affinity — so it arrives as a plain string
// that sql.NullTime refuses outright.
