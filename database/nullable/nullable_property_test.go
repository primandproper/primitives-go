package nullable_test

import (
	"database/sql"
	"math"
	"strconv"
	"testing"
	"time"

	"github.com/primandproper/primitives-go/v3/database/nullable"

	"github.com/shoenig/test"
	"github.com/shoenig/test/must"
	"pgregory.net/rapid"
)

// Every pointer below is drawn nil some of the time, so NULL is in play
// throughout. The conversions from a value rather than a pointer have no NULL,
// and round trip for every value.

func times() *rapid.Generator[time.Time] {
	return rapid.Custom(func(t *rapid.T) time.Time {
		return time.Unix(rapid.Int64Range(-1<<40, 1<<40).Draw(t, "seconds"), rapid.Int64Range(0, 999_999_999).Draw(t, "nanoseconds"))
	})
}

func TestProperty_NullString_RoundTrip(T *testing.T) {
	T.Parallel()

	rapid.Check(T, func(t *rapid.T) {
		want := rapid.Ptr(rapid.String(), true).Draw(t, "pointer")
		test.Eq(t, want, nullable.StringPointerFromNullString(nullable.NullStringFromStringPointer(want)))

		value := rapid.String().Draw(t, "value")
		test.EqOp(t, value, nullable.StringFromNullString(nullable.NullStringFromString(value)))
	})
}

func TestProperty_NullTime_RoundTrip(T *testing.T) {
	T.Parallel()

	rapid.Check(T, func(t *rapid.T) {
		want := rapid.Ptr(times(), true).Draw(t, "pointer")
		test.Eq(t, want, nullable.TimePointerFromNullTime(nullable.NullTimeFromTimePointer(want)))

		value := times().Draw(t, "value")
		test.EqOp(t, value, nullable.TimeFromNullTime(nullable.NullTimeFromTime(value)))
	})
}

// TestProperty_NullBool_RoundTrip reads a nil pointer back as false, there being
// no conversion from a sql.NullBool to a pointer.
func TestProperty_NullBool_RoundTrip(T *testing.T) {
	T.Parallel()

	rapid.Check(T, func(t *rapid.T) {
		pointer := rapid.Ptr(rapid.Bool(), true).Draw(t, "pointer")
		converted := nullable.NullBoolFromBoolPointer(pointer)
		test.EqOp(t, pointer != nil, converted.Valid)
		test.EqOp(t, pointer != nil && *pointer, nullable.BoolFromNullBool(converted))

		value := rapid.Bool().Draw(t, "value")
		test.EqOp(t, value, nullable.BoolFromNullBool(nullable.NullBoolFromBool(value)))
	})
}

func TestProperty_NullInt32_RoundTrip(T *testing.T) {
	T.Parallel()

	rapid.Check(T, func(t *rapid.T) {
		signed := rapid.Ptr(rapid.Int32(), true).Draw(t, "int32")
		test.Eq(t, signed, nullable.Int32PointerFromNullInt32(nullable.NullInt32FromInt32Pointer(signed)))

		short := rapid.Ptr(rapid.Uint16(), true).Draw(t, "uint16")
		gotShort, err := nullable.Uint16PointerFromNullInt32(nullable.NullInt32FromUint16Pointer(short))
		must.NoError(t, err)
		test.Eq(t, short, gotShort)

		value := rapid.Uint16().Draw(t, "uint16 value")
		gotShort, err = nullable.Uint16PointerFromNullInt32(nullable.NullInt32FromUint16(value))
		must.NoError(t, err)
		test.Eq(t, &value, gotShort)

		// A uint8 has no conversion of its own back, so it is read as an int32.
		octet := rapid.Ptr(rapid.Uint8(), true).Draw(t, "uint8")
		gotOctet := nullable.Int32PointerFromNullInt32(nullable.NullInt32FromUint8Pointer(octet))
		must.EqOp(t, octet == nil, gotOctet == nil)

		if octet != nil {
			test.EqOp(t, int32(*octet), *gotOctet)
		}

		// The largest uint32 a sql.NullInt32 holds is math.MaxInt32; the rest are
		// TestProperty_NullInteger_OutOfRangeIsAnError's.
		long := rapid.Ptr(rapid.Uint32Max(math.MaxInt32), true).Draw(t, "uint32")
		converted, err := nullable.NullInt32FromUint32Pointer(long)
		must.NoError(t, err)

		gotLong, err := nullable.Uint32PointerFromNullInt32(converted)
		must.NoError(t, err)
		test.Eq(t, long, gotLong)
	})
}

func TestProperty_NullInt64_RoundTrip(T *testing.T) {
	T.Parallel()

	rapid.Check(T, func(t *rapid.T) {
		want := rapid.Ptr(rapid.Uint32(), true).Draw(t, "uint32")

		got, err := nullable.Uint32PointerFromNullInt64(nullable.NullInt64FromUint32Pointer(want))
		must.NoError(t, err)
		test.Eq(t, want, got)
	})
}

func TestProperty_NullInteger_OutOfRangeIsAnError(T *testing.T) {
	T.Parallel()

	rapid.Check(T, func(t *rapid.T) {
		tooLong := rapid.Uint32Min(math.MaxInt32+1).Draw(t, "above int32")
		converted, err := nullable.NullInt32FromUint32Pointer(&tooLong)
		test.ErrorIs(t, err, strconv.ErrRange)
		test.EqOp(t, sql.NullInt32{}, converted)

		negative := rapid.Int32Max(-1).Draw(t, "negative")
		notShort := rapid.OneOf(rapid.Just(negative), rapid.Int32Min(math.MaxUint16+1)).Draw(t, "not a uint16")
		short, err := nullable.Uint16PointerFromNullInt32(sql.NullInt32{Int32: notShort, Valid: true})
		test.ErrorIs(t, err, strconv.ErrRange)
		test.Nil(t, short)

		long, err := nullable.Uint32PointerFromNullInt32(sql.NullInt32{Int32: negative, Valid: true})
		test.ErrorIs(t, err, strconv.ErrRange)
		test.Nil(t, long)

		notLong := rapid.OneOf(rapid.Int64Max(-1), rapid.Int64Min(math.MaxUint32+1)).Draw(t, "not a uint32")
		long, err = nullable.Uint32PointerFromNullInt64(sql.NullInt64{Int64: notLong, Valid: true})
		test.ErrorIs(t, err, strconv.ErrRange)
		test.Nil(t, long)
	})
}

// TestProperty_NullFloat_RoundTrip covers the floats, which travel as strings.
// The infinities are drawn explicitly. NaN is not: it does not equal itself.
func TestProperty_NullFloat_RoundTrip(T *testing.T) {
	T.Parallel()

	singles := rapid.OneOf(rapid.Float32(), rapid.SampledFrom([]float32{
		0, math.MaxFloat32, -math.MaxFloat32, math.SmallestNonzeroFloat32, float32(math.Inf(1)), float32(math.Inf(-1)),
	}))
	doubles := rapid.OneOf(rapid.Float64(), rapid.SampledFrom([]float64{
		0, math.MaxFloat64, -math.MaxFloat64, math.SmallestNonzeroFloat64, math.Inf(1), math.Inf(-1),
	}))

	rapid.Check(T, func(t *rapid.T) {
		single := rapid.Ptr(singles, true).Draw(t, "float32")
		gotSingle, err := nullable.Float32PointerFromNullString(nullable.NullStringFromFloat32Pointer(single))
		must.NoError(t, err)
		test.Eq(t, single, gotSingle)

		value := singles.Draw(t, "float32 value")
		got, err := nullable.Float32FromNullString(nullable.NullStringFromFloat32(value))
		must.NoError(t, err)
		test.EqOp(t, value, got)

		got, err = nullable.Float32FromString(nullable.StringFromFloat32(value))
		must.NoError(t, err)
		test.EqOp(t, value, got)

		double := rapid.Ptr(doubles, true).Draw(t, "float64")
		gotDouble, err := nullable.Float64PointerFromNullString(nullable.NullStringFromFloat64Pointer(double))
		must.NoError(t, err)
		test.Eq(t, double, gotDouble)
	})
}

// TestProperty_NullFloat_OutOfRangeIsAnError starts at twice the largest
// float32, because a value a hair above it rounds down to it rather than being
// out of range.
func TestProperty_NullFloat_OutOfRangeIsAnError(T *testing.T) {
	T.Parallel()

	rapid.Check(T, func(t *rapid.T) {
		sign := rapid.SampledFrom([]string{"", "-"}).Draw(t, "sign")

		tooLarge := sign + nullable.StringFromFloat64(rapid.Float64Min(2*math.MaxFloat32).Draw(t, "above float32"))

		single, err := nullable.Float32PointerFromNullString(sql.NullString{String: tooLarge, Valid: true})
		test.ErrorIs(t, err, strconv.ErrRange)
		test.Nil(t, single)

		_, err = nullable.Float32FromNullString(sql.NullString{String: tooLarge, Valid: true})
		test.ErrorIs(t, err, strconv.ErrRange)

		_, err = nullable.Float32FromString(tooLarge)
		test.ErrorIs(t, err, strconv.ErrRange)

		// math.MaxFloat64 has 309 digits, so any number with 310 is past it.
		tooLarge = sign + rapid.StringMatching(`[1-9][0-9]{309}`).Draw(t, "above float64")

		double, err := nullable.Float64PointerFromNullString(sql.NullString{String: tooLarge, Valid: true})
		test.ErrorIs(t, err, strconv.ErrRange)
		test.Nil(t, double)
	})
}
