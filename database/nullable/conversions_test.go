package nullable

import (
	"database/sql"
	"strconv"
	"testing"

	"github.com/shoenig/test"
	"github.com/shoenig/test/must"
)

func TestConversions(T *testing.T) {
	T.Parallel()

	type converted struct {
		temp  *float32
		order *uint16
		ratio float32
	}

	convert := func(temp sql.NullString, order sql.NullInt32, ratio sql.NullString) (converted, error) {
		var c Conversions

		out := converted{
			temp:  c.Value(Float32PointerFromNullString(temp)),
			order: c.Value(Uint16PointerFromNullInt32(order)),
			ratio: c.Value(Float32FromNullString(ratio)),
		}

		return out, c.Err()
	}

	T.Run("with no failure", func(t *testing.T) {
		t.Parallel()

		actual, err := convert(NullStringFromString("62.5"), NullInt32FromUint16(3), NullStringFromString("0.5"))
		must.NoError(t, err)
		test.Eq(t, new(float32(62.5)), actual.temp)
		test.Eq(t, new(uint16(3)), actual.order)
		test.EqOp(t, float32(0.5), actual.ratio)
	})

	T.Run("with NULLs", func(t *testing.T) {
		t.Parallel()

		actual, err := convert(sql.NullString{}, sql.NullInt32{}, sql.NullString{})
		must.NoError(t, err)
		test.Nil(t, actual.temp)
		test.Nil(t, actual.order)
		test.EqOp(t, float32(0), actual.ratio)
	})

	T.Run("keeps every failure", func(t *testing.T) {
		t.Parallel()

		actual, err := convert(NullStringFromString("warm"), sql.NullInt32{Int32: -1, Valid: true}, NullStringFromString("0.5"))
		must.Error(t, err)
		test.ErrorIs(t, err, strconv.ErrSyntax)
		test.ErrorIs(t, err, strconv.ErrRange)
		test.Nil(t, actual.temp)
		test.Nil(t, actual.order)
		test.EqOp(t, float32(0.5), actual.ratio)
	})

	T.Run("keeps a failure past a later success", func(t *testing.T) {
		t.Parallel()

		var c Conversions
		test.NoError(t, c.Err())

		c.Value(Float32FromString("warm"))
		c.Value(Float32FromString("0.5"))
		test.ErrorIs(t, c.Err(), strconv.ErrSyntax)
	})
}
