package database

import (
	"strings"
	"time"
)

// CoerceTime normalizes whatever a driver hands back for a timestamp read as
// `any`, reporting whether it recognized one.
//
// Timestamps are scanned as `any` rather than sql.NullTime because the drivers
// disagree. pgx and go-sql-driver return a time.Time, but modernc's SQLite
// driver stores a bound time.Time as Go's own String() rendering, and an
// aggregate over such a column loses the declared DATETIME affinity — so it
// comes back as a plain string that sql.NullTime refuses outright.
//
// A NULL reports false, and callers treat that as "no value" rather than as the
// zero time: an empty backlog is not a row created at the epoch.
func CoerceTime(v any) (time.Time, bool) {
	var s string

	switch typed := v.(type) {
	case nil:
		return time.Time{}, false
	case time.Time:
		return typed, true
	case string:
		s = typed
	case []byte:
		s = string(typed)
	default:
		return time.Time{}, false
	}

	// String() on a time carrying a monotonic reading, which is what time.Now()
	// returns, appends it as " m=+0.008". It is not part of the timestamp and no
	// layout matches it.
	s, _, _ = strings.Cut(s, " m=")

	// Go's String() layout comes first: it is what the SQLite path actually
	// produces, and the others are here so a driver change does not silently
	// zero the value.
	for _, layout := range []string{
		"2006-01-02 15:04:05.999999999 -0700 MST",
		// String() again, for a zone with no name or one named for its offset
		// ("+0545 +0545"). It prints the offset where the abbreviation goes,
		// and MST does not match one written with minutes.
		"2006-01-02 15:04:05.999999999 -0700 -0700",
		time.RFC3339Nano,
		"2006-01-02 15:04:05.999999999-07:00",
		"2006-01-02 15:04:05.999999999",
		"2006-01-02 15:04:05",
	} {
		if parsed, parseErr := time.Parse(layout, s); parseErr == nil {
			return parsed, true
		}
	}

	return time.Time{}, false
}

// BlobOrNil maps an empty encoding to a SQL NULL rather than an empty blob.
//
// "No value" and "an empty value" mean the same thing in every column in this
// module that holds an encoded payload — no request, no failure map, no
// snapshot — and storing two renderings of it would make the round trip depend
// on which call site wrote the row: one reader gets nil back and another gets a
// zero-length slice, from rows that were written to mean the same thing.
func BlobOrNil(b []byte) any {
	if len(b) == 0 {
		return nil
	}

	return b
}

// CursorOrder reports the ORDER BY direction and the comparison operator a
// keyset-paginated read uses for a given sort direction.
//
// It is one function because the two halves have to agree and nothing checks
// that they do. A descending page that kept "id > cursor" reads the wrong side
// of the boundary: the first page comes back, and every page after it skips
// straight past the rows the caller asked for. That failure produces no error
// and no empty result — just a listing quietly missing its middle.
func CursorOrder(descending bool) (direction, comparison string) {
	if descending {
		return "DESC", " < "
	}

	return "ASC", " > "
}
