package zerolog

import (
	"bytes"
	"encoding/json"
	"io"
	"os"
	"testing"

	"github.com/primandproper/primitives-go/v2/observability/logging"

	"github.com/shoenig/test"
	"github.com/shoenig/test/must"
)

// decodeLines reads back every JSON line written to buf.
func decodeLines(t *testing.T, buf *bytes.Buffer) []map[string]any {
	t.Helper()

	var records []map[string]any
	for dec := json.NewDecoder(buf); dec.More(); {
		var record map[string]any
		must.NoError(t, dec.Decode(&record))
		records = append(records, record)
	}

	return records
}

func TestWithWriter(T *testing.T) {
	T.Parallel()

	T.Run("a derived logger writes to the same writer", func(t *testing.T) {
		t.Parallel()

		var buf bytes.Buffer
		l := NewZerologLogger(logging.InfoLevel, WithWriter(&buf))

		l.Info("from the parent")
		l.WithName("child").Info("from the child")

		records := decodeLines(t, &buf)
		must.SliceLen(t, 2, records)

		test.Eq(t, any("from the parent"), records[0]["message"])
		test.MapNotContainsKey(t, records[0], logging.LoggerNameKey)

		test.Eq(t, any("from the child"), records[1]["message"])
		test.Eq(t, any("child"), records[1][logging.LoggerNameKey])
	})

	T.Run("nil falls back to stdout", func(t *testing.T) {
		t.Parallel()

		test.EqOp(t, io.Writer(os.Stdout), newOptions([]Option{WithWriter(nil)}).writer)

		l := NewZerologLogger(logging.InfoLevel, WithWriter(nil))
		l.Info(t.Name())
	})

	T.Run("a later nil undoes an earlier writer", func(t *testing.T) {
		t.Parallel()

		var buf bytes.Buffer
		test.EqOp(t, io.Writer(os.Stdout), newOptions([]Option{WithWriter(&buf), WithWriter(nil)}).writer)
	})

	T.Run("absent means stdout", func(t *testing.T) {
		t.Parallel()

		test.EqOp(t, io.Writer(os.Stdout), newOptions(nil).writer)
	})
}
