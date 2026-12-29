package database

import (
	"fmt"
	"testing"
	"time"

	"github.com/shoenig/test"
	"github.com/shoenig/test/must"
	"pgregory.net/rapid"
)

// The bounds of a generated instant: a day inside years 1 and 9999, so that no
// zone's offset carries the local year out of the four digits every one of
// these layouts spells a year with.
var (
	earliestInstant = time.Date(1, time.January, 2, 0, 0, 0, 0, time.UTC)
	latestInstant   = time.Date(9999, time.December, 30, 0, 0, 0, 0, time.UTC)
)

func anyInstant() *rapid.Generator[time.Time] {
	return rapid.Custom(func(t *rapid.T) time.Time {
		sec := rapid.Int64Range(earliestInstant.Unix(), latestInstant.Unix()).Draw(t, "unixSeconds")
		nsec := rapid.Int64Range(0, int64(time.Second)-1).Draw(t, "nanoseconds")

		return time.Unix(sec, nsec).UTC()
	})
}

// zone generates a location named the ways Go names one: UTC, a zone with an
// alphabetic abbreviation, one the tz database abbreviates to its own offset
// ("+03" for Istanbul, "+0545" for Kathmandu), and the nameless zone time.Parse
// gives a time whose offset is not the local one.
//
// Offsets are whole minutes, because no layout here spells seconds: String()
// drops them, so the instant is lost before CoerceTime sees it. That leaves out
// local mean time, from before standard zones. It also leaves out names an
// application invents with time.FixedZone, which no driver hands back and which
// Go's own parser does not promise to read.
func zone() *rapid.Generator[*time.Location] {
	return rapid.Custom(func(t *rapid.T) *time.Location {
		// The range in civil use, UTC-12 to UTC+14.
		minutes := rapid.IntRange(-12*60, 14*60).Draw(t, "offsetMinutes")

		switch kind := rapid.SampledFrom([]string{"utc", "alphabetic", "numeric", "nameless"}).Draw(t, "zone"); kind {
		case "utc":
			return time.UTC
		case "alphabetic":
			name := rapid.SampledFrom([]string{"EST", "MSK", "CEST", "NZDT", "ACWST", "WITA", "ChST"}).Draw(t, "name")

			return time.FixedZone(name, minutes*60)
		case "numeric":
			sign, size := '+', minutes
			if minutes < 0 {
				sign, size = '-', -minutes
			}

			name := fmt.Sprintf("%c%02d", sign, size/60)
			if size%60 != 0 {
				name += fmt.Sprintf("%02d", size%60)
			}

			return time.FixedZone(name, minutes*60)
		default:
			return time.FixedZone("", minutes*60)
		}
	})
}

// driverFormat is one rendering CoerceTime documents reading.
type driverFormat struct {
	format    func(time.Time) string
	name      string
	precision time.Duration
}

var driverFormats = []driverFormat{
	{name: "go String()", precision: time.Nanosecond, format: time.Time.String},
	{name: "RFC3339", precision: time.Nanosecond, format: func(t time.Time) string {
		return t.Format(time.RFC3339Nano)
	}},
	{name: "space offset", precision: time.Nanosecond, format: func(t time.Time) string {
		return t.Format("2006-01-02 15:04:05.999999999-07:00")
	}},
	// The naive formats carry no offset and are read as UTC, so UTC is what a
	// driver has to have written for the instant to be in them at all.
	{name: "naive fractional", precision: time.Nanosecond, format: func(t time.Time) string {
		return t.UTC().Format("2006-01-02 15:04:05.999999999")
	}},
	{name: "naive second", precision: time.Second, format: func(t time.Time) string {
		return t.UTC().Format(time.DateTime)
	}},
}

// TestProperty_CoerceTime_ReadsEveryDriverFormat checks that CoerceTime of a
// rendered instant is that instant, to the precision of the rendering, as a
// string and as bytes.
func TestProperty_CoerceTime_ReadsEveryDriverFormat(T *testing.T) {
	T.Parallel()

	for _, f := range driverFormats {
		T.Run(f.name, func(t *testing.T) {
			t.Parallel()

			rapid.Check(t, func(rt *rapid.T) {
				instant := anyInstant().Draw(rt, "instant")
				raw := f.format(instant.In(zone().Draw(rt, "location")))

				for _, value := range []any{raw, []byte(raw)} {
					got, ok := CoerceTime(value)
					must.True(rt, ok, must.Sprintf("%T %q", value, raw))
					test.True(rt, instant.Truncate(f.precision).Equal(got), test.Sprintf("%T %q: got %s", value, raw, got))
				}
			})
		})
	}
}

// TestProperty_CoerceTime_IgnoresMonotonicReading checks the suffix String()
// adds to a time carrying a monotonic reading. It is appended by hand because a
// time built from a drawn instant has no such reading.
func TestProperty_CoerceTime_IgnoresMonotonicReading(T *testing.T) {
	T.Parallel()

	rapid.Check(T, func(t *rapid.T) {
		instant := anyInstant().Draw(t, "instant")
		raw := fmt.Sprintf("%s m=%s%d.%09d",
			instant.In(zone().Draw(t, "location")),
			rapid.SampledFrom([]string{"+", "-"}).Draw(t, "sign"),
			rapid.Uint32().Draw(t, "monotonicSeconds"),
			rapid.IntRange(0, int(time.Second)-1).Draw(t, "monotonicNanoseconds"),
		)

		got, ok := CoerceTime(raw)
		must.True(t, ok, must.Sprintf("%q", raw))
		test.True(t, instant.Equal(got), test.Sprintf("%q: got %s", raw, got))
	})
}

// TestProperty_CoerceTime_NeverPanics feeds it arbitrary text, and text spliced
// out of real timestamps so that the parser gets past the first character. An
// unrecognized value has to come back as the zero time, and the string and byte
// forms of one value have to agree.
func TestProperty_CoerceTime_NeverPanics(T *testing.T) {
	T.Parallel()

	fragment := rapid.SampledFrom([]string{
		"2026-07-27", "0000-00-00", "T", " ", "12:00:00", "24:61:61", ".", "999999999",
		"Z", "+0300", "-07:00", "+", "UTC", "GMT", "GMT+3", " m=", "+0.008", "\x00", "\xff",
	})

	text := rapid.OneOf(
		rapid.SliceOf(rapid.Byte()),
		rapid.Map(rapid.String(), func(s string) []byte { return []byte(s) }),
		rapid.Map(rapid.SliceOf(fragment), func(parts []string) []byte {
			var joined []byte
			for _, part := range parts {
				joined = append(joined, part...)
			}

			return joined
		}),
	)

	rapid.Check(T, func(t *rapid.T) {
		raw := text.Draw(t, "raw")

		fromBytes, bytesOK := CoerceTime(raw)
		fromString, stringOK := CoerceTime(string(raw))

		test.EqOp(t, stringOK, bytesOK)
		test.True(t, fromString.Equal(fromBytes))

		if !stringOK {
			test.True(t, fromString.IsZero())
		}
	})
}
