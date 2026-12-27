package postgres

import (
	"context"
	"errors"
	"slices"
	"strconv"
	"testing"

	"github.com/primandproper/primitives-go/v3/observability/tracing"
	tracingnoop "github.com/primandproper/primitives-go/v3/observability/tracing/noop"

	"github.com/DATA-DOG/go-sqlmock"
	"github.com/XSAM/otelsql"
	"github.com/jackc/pgx/v5"
	"github.com/jackc/pgx/v5/pgconn"
	"github.com/shoenig/test"
	"github.com/shoenig/test/must"
	"go.opentelemetry.io/otel/attribute"
	"go.opentelemetry.io/otel/codes"
	sdktrace "go.opentelemetry.io/otel/sdk/trace"
	"go.opentelemetry.io/otel/sdk/trace/tracetest"
	"go.opentelemetry.io/otel/trace"
)

// recordingTracerProvider builds a tracing.Provider that keeps every span it is
// given, so a test can read back what the pgx tracer emitted.
func recordingTracerProvider(t *testing.T) (tracing.Provider, *tracetest.SpanRecorder) {
	t.Helper()

	recorder := tracetest.NewSpanRecorder()
	provider := sdktrace.NewTracerProvider(sdktrace.WithSpanProcessor(recorder))

	t.Cleanup(func() {
		must.NoError(t, provider.Shutdown(context.Background()))
	})

	return provider, recorder
}

// buildRecordingPgxTracer is newPgxTracer against a recording provider.
func buildRecordingPgxTracer(t *testing.T, logQueries bool) (*pgxTracer, *tracetest.SpanRecorder) {
	t.Helper()

	provider, recorder := recordingTracerProvider(t)

	tracer := newPgxTracer(provider, spanAttributes, logQueries)
	must.NotNil(t, tracer)

	return tracer, recorder
}

func attributeValue(t *testing.T, span sdktrace.ReadOnlySpan, key attribute.Key) (attribute.Value, bool) {
	t.Helper()

	attributes := span.Attributes()
	for i := range attributes {
		if attributes[i].Key == key {
			return attributes[i].Value, true
		}
	}

	return attribute.Value{}, false
}

func TestNewPgxTracer(T *testing.T) {
	T.Parallel()

	T.Run("absent tracer provider means no tracer at all", func(t *testing.T) {
		t.Parallel()

		test.Nil(t, newPgxTracer(nil, spanAttributes, true))
	})

	T.Run("a provider yields a tracer carrying the client's attributes", func(t *testing.T) {
		t.Parallel()

		tracer := newPgxTracer(tracingnoop.NewTracerProvider(), spanAttributes, false)
		must.NotNil(t, tracer)
		test.Eq(t, spanAttributes, tracer.attributes)
		test.False(t, tracer.logQueries)
	})
}

func attributeKeys(span sdktrace.ReadOnlySpan) []attribute.Key {
	attributes := span.Attributes()
	keys := make([]attribute.Key, 0, len(attributes))

	for i := range attributes {
		keys = append(keys, attributes[i].Key)
	}

	slices.Sort(keys)

	return keys
}

// The pgx tracer's query text key is a copy of otelsql's decision, so this runs
// the same statement through both and compares what they said. An otelsql
// upgrade that renames the attribute, or that brings the environment variable
// back, fails here.
func TestPgxTracer_AgreesWithOtelsql(T *testing.T) {
	for _, optIn := range []string{"", "database", "database/dup", "http/dup,database/dup", "unknown"} {
		T.Run("opt-in "+strconv.Quote(optIn), func(t *testing.T) {
			t.Setenv("OTEL_SEMCONV_STABILITY_OPT_IN", optIn)

			const statement = "SELECT 1"

			tracer, native := buildRecordingPgxTracer(t, true)
			ctx := tracer.TraceQueryStart(t.Context(), nil, pgx.TraceQueryStartData{SQL: statement})
			tracer.TraceQueryEnd(ctx, nil, pgx.TraceQueryEndData{})

			mockDB, mock, err := sqlmock.NewWithDSN(t.Name())
			must.NoError(t, err)
			t.Cleanup(func() { _ = mockDB.Close() })
			mock.ExpectExec(statement).WillReturnResult(sqlmock.NewResult(0, 0))

			provider, derived := recordingTracerProvider(t)
			db, err := otelsql.Open("sqlmock", t.Name(),
				otelsql.WithAttributes(spanAttributes...),
				otelsql.WithTracerProvider(provider),
			)
			must.NoError(t, err)
			t.Cleanup(func() { _ = db.Close() })

			_, err = db.ExecContext(t.Context(), statement)
			must.NoError(t, err)

			nativeSpans := native.Ended()
			must.SliceLen(t, 1, nativeSpans)

			derivedSpans := slices.DeleteFunc(derived.Ended(), func(span sdktrace.ReadOnlySpan) bool {
				return span.Name() != "sql.conn.exec"
			})
			must.SliceLen(t, 1, derivedSpans)

			expected := []attribute.Key{"db.query.text", "service.name"}
			test.Eq(t, expected, attributeKeys(nativeSpans[0]))
			test.Eq(t, expected, attributeKeys(derivedSpans[0]))

			for _, span := range []sdktrace.ReadOnlySpan{nativeSpans[0], derivedSpans[0]} {
				text, ok := attributeValue(t, span, "db.query.text")
				must.True(t, ok)
				test.EqOp(t, statement, text.AsString())
			}
		})
	}
}

func TestPgxTracer_Query(T *testing.T) {
	T.Parallel()

	T.Run("spans a native query under the standard path's conventions", func(t *testing.T) {
		t.Parallel()

		tracer, recorder := buildRecordingPgxTracer(t, true)

		ctx := tracer.TraceQueryStart(t.Context(), nil, pgx.TraceQueryStartData{SQL: "SELECT 1"})
		tracer.TraceQueryEnd(ctx, nil, pgx.TraceQueryEndData{CommandTag: pgconn.NewCommandTag("SELECT 1")})

		spans := recorder.Ended()
		must.SliceLen(t, 1, spans)
		test.EqOp(t, pgxQuerySpanName, spans[0].Name())
		test.EqOp(t, trace.SpanKindClient, spans[0].SpanKind())
		test.EqOp(t, codes.Unset, spans[0].Status().Code)

		service, ok := attributeValue(t, spans[0], "service.name")
		must.True(t, ok)
		test.EqOp(t, "database", service.AsString())

		statement, ok := attributeValue(t, spans[0], "db.query.text")
		must.True(t, ok)
		test.EqOp(t, "SELECT 1", statement.AsString())
	})

	T.Run("omits the query text when the config opted out", func(t *testing.T) {
		t.Parallel()

		tracer, recorder := buildRecordingPgxTracer(t, false)

		ctx := tracer.TraceQueryStart(t.Context(), nil, pgx.TraceQueryStartData{SQL: "SELECT secret"})
		tracer.TraceQueryEnd(ctx, nil, pgx.TraceQueryEndData{})

		spans := recorder.Ended()
		must.SliceLen(t, 1, spans)

		_, ok := attributeValue(t, spans[0], "db.query.text")
		test.False(t, ok)
	})

	T.Run("records the failure on the span", func(t *testing.T) {
		t.Parallel()

		tracer, recorder := buildRecordingPgxTracer(t, true)
		expected := errors.New("relation does not exist")

		ctx := tracer.TraceQueryStart(t.Context(), nil, pgx.TraceQueryStartData{SQL: "SELECT 1"})
		tracer.TraceQueryEnd(ctx, nil, pgx.TraceQueryEndData{Err: expected})

		spans := recorder.Ended()
		must.SliceLen(t, 1, spans)
		test.EqOp(t, codes.Error, spans[0].Status().Code)
		must.SliceLen(t, 1, spans[0].Events())
		test.EqOp(t, "exception", spans[0].Events()[0].Name)
	})

	T.Run("skips a statement the derived database/sql surface already spanned", func(t *testing.T) {
		t.Parallel()

		tracer, recorder := buildRecordingPgxTracer(t, true)

		marked := markDerivedSurface(t.Context())

		ctx := tracer.TraceQueryStart(marked, nil, pgx.TraceQueryStartData{SQL: "SELECT 1"})
		test.EqOp(t, marked, ctx)

		tracer.TraceQueryEnd(ctx, nil, pgx.TraceQueryEndData{Err: errors.New("also ignored")})

		test.SliceEmpty(t, recorder.Ended())
	})
}

func TestPgxTracer_Batch(T *testing.T) {
	T.Parallel()

	T.Run("one span for the batch with an event per statement", func(t *testing.T) {
		t.Parallel()

		tracer, recorder := buildRecordingPgxTracer(t, true)

		ctx := tracer.TraceBatchStart(t.Context(), nil, pgx.TraceBatchStartData{})
		tracer.TraceBatchQuery(ctx, nil, pgx.TraceBatchQueryData{SQL: "INSERT INTO a VALUES (1)"})
		tracer.TraceBatchQuery(ctx, nil, pgx.TraceBatchQueryData{SQL: "INSERT INTO a VALUES (2)"})
		tracer.TraceBatchEnd(ctx, nil, pgx.TraceBatchEndData{})

		spans := recorder.Ended()
		must.SliceLen(t, 1, spans)
		test.EqOp(t, pgxBatchSpanName, spans[0].Name())

		events := spans[0].Events()
		must.SliceLen(t, 2, events)
		test.EqOp(t, pgxBatchQueryEvent, events[0].Name)
		must.SliceLen(t, 1, events[0].Attributes)
		test.EqOp(t, attribute.Key("db.query.text"), events[0].Attributes[0].Key)
		test.EqOp(t, "INSERT INTO a VALUES (1)", events[0].Attributes[0].Value.AsString())

		// The batch is not the statement, so the span itself names no SQL.
		_, ok := attributeValue(t, spans[0], "db.query.text")
		test.False(t, ok)
	})

	T.Run("a statement that failed midway is recorded on the batch span", func(t *testing.T) {
		t.Parallel()

		tracer, recorder := buildRecordingPgxTracer(t, false)

		ctx := tracer.TraceBatchStart(t.Context(), nil, pgx.TraceBatchStartData{})
		tracer.TraceBatchQuery(ctx, nil, pgx.TraceBatchQueryData{SQL: "boom", Err: errors.New("boom")})
		tracer.TraceBatchEnd(ctx, nil, pgx.TraceBatchEndData{Err: errors.New("boom")})

		spans := recorder.Ended()
		must.SliceLen(t, 1, spans)
		test.EqOp(t, codes.Error, spans[0].Status().Code)

		// One event for the statement, one for the failure it reported, and one
		// for the batch's own.
		events := spans[0].Events()
		must.SliceLen(t, 3, events)
		test.EqOp(t, pgxBatchQueryEvent, events[0].Name)
		test.SliceEmpty(t, events[0].Attributes)
	})

	T.Run("skips a batch from the derived surface", func(t *testing.T) {
		t.Parallel()

		tracer, recorder := buildRecordingPgxTracer(t, true)

		ctx := tracer.TraceBatchStart(markDerivedSurface(t.Context()), nil, pgx.TraceBatchStartData{})
		tracer.TraceBatchQuery(ctx, nil, pgx.TraceBatchQueryData{SQL: "SELECT 1"})
		tracer.TraceBatchEnd(ctx, nil, pgx.TraceBatchEndData{})

		test.SliceEmpty(t, recorder.Ended())
	})
}

func TestPgxTracer_CopyFrom(T *testing.T) {
	T.Parallel()

	T.Run("names the copy it runs", func(t *testing.T) {
		t.Parallel()

		tracer, recorder := buildRecordingPgxTracer(t, true)

		ctx := tracer.TraceCopyFromStart(t.Context(), nil, pgx.TraceCopyFromStartData{
			TableName:   pgx.Identifier{"public", "users"},
			ColumnNames: []string{"id", "name"},
		})
		tracer.TraceCopyFromEnd(ctx, nil, pgx.TraceCopyFromEndData{})

		spans := recorder.Ended()
		must.SliceLen(t, 1, spans)
		test.EqOp(t, pgxCopyFromSpanName, spans[0].Name())

		statement, ok := attributeValue(t, spans[0], "db.query.text")
		must.True(t, ok)
		test.EqOp(t, `COPY "public"."users" (id, name) FROM STDIN`, statement.AsString())
	})
}

func TestPgxTracer_Prepare(T *testing.T) {
	T.Parallel()

	T.Run("spans an explicit prepare", func(t *testing.T) {
		t.Parallel()

		tracer, recorder := buildRecordingPgxTracer(t, true)

		ctx := tracer.TracePrepareStart(t.Context(), nil, pgx.TracePrepareStartData{Name: "s1", SQL: "SELECT 1"})
		tracer.TracePrepareEnd(ctx, nil, pgx.TracePrepareEndData{AlreadyPrepared: true})

		spans := recorder.Ended()
		must.SliceLen(t, 1, spans)
		test.EqOp(t, pgxPrepareSpanName, spans[0].Name())

		statement, ok := attributeValue(t, spans[0], "db.query.text")
		must.True(t, ok)
		test.EqOp(t, "SELECT 1", statement.AsString())
	})

	T.Run("a prepare nested inside a query ends its own span", func(t *testing.T) {
		t.Parallel()

		tracer, recorder := buildRecordingPgxTracer(t, true)

		queryCtx := tracer.TraceQueryStart(t.Context(), nil, pgx.TraceQueryStartData{SQL: "SELECT 1"})
		prepareCtx := tracer.TracePrepareStart(queryCtx, nil, pgx.TracePrepareStartData{SQL: "SELECT 1"})
		tracer.TracePrepareEnd(prepareCtx, nil, pgx.TracePrepareEndData{})
		tracer.TraceQueryEnd(queryCtx, nil, pgx.TraceQueryEndData{})

		spans := recorder.Ended()
		must.SliceLen(t, 2, spans)
		test.EqOp(t, pgxPrepareSpanName, spans[0].Name())
		test.EqOp(t, pgxQuerySpanName, spans[1].Name())
		test.EqOp(t, spans[1].SpanContext().SpanID(), spans[0].Parent().SpanID())
	})
}

func TestPgxSpanFromContext(T *testing.T) {
	T.Parallel()

	T.Run("reports nothing for a context that never held a span", func(t *testing.T) {
		t.Parallel()

		_, ok := pgxSpanFromContext(t.Context())
		test.False(t, ok)
	})

	T.Run("reports nothing for a nil context", func(t *testing.T) {
		t.Parallel()

		//nolint:staticcheck // the nil guard is the thing under test.
		_, ok := pgxSpanFromContext(nil)
		test.False(t, ok)
	})
}
