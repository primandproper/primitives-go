package postgres

import (
	"context"
	"database/sql"
	stderrors "errors"
	"testing"

	"github.com/primandproper/primitives-go/v3/database"
	"github.com/primandproper/primitives-go/v3/observability/tracing"
	"github.com/primandproper/primitives-go/v3/testutils/containers/pgtest"

	"github.com/jackc/pgx/v5"
	"github.com/jackc/pgx/v5/pgconn"
	"github.com/shoenig/test"
	"github.com/shoenig/test/must"
	sdktrace "go.opentelemetry.io/otel/sdk/trace"
	"go.opentelemetry.io/otel/sdk/trace/tracetest"
)

// The claim this file exists to check is one no unit test can make: that a
// statement issued through the native pgx pools is spanned, and that a statement
// issued through the derived database/sql handles is spanned exactly once
// despite both surfaces running on the same connections. Only a real server
// exercises the pgx stdlib driver's path into *pgx.Conn, which is where the
// double-tracing would otherwise happen.

// otelsqlScope is the instrumentation scope the database/sql spans carry, which
// is what tells them apart from the native ones sharing their name.
const otelsqlScope = "github.com/XSAM/otelsql"

// tracedClient stands a client up with a recorder of its own, so that subtests
// asserting on span counts do not have to read each other's spans out of a
// shared one.
func tracedClient(t *testing.T, connectionString string) (*Client, tracing.Provider, *tracetest.SpanRecorder) {
	t.Helper()

	provider, recorder := recordingTracerProvider(t)

	client, err := NewDatabaseClient(
		t.Context(),
		&testClientConfig{connectionString: connectionString, logQueries: true},
		WithTracerProvider(provider),
	)
	must.NoError(t, err)
	t.Cleanup(func() { _ = client.Close() })

	return client, provider, recorder
}

// spansNamed collects the recorded spans with the given name, having first
// drained whatever the provider is still holding.
func spansNamed(
	t *testing.T,
	provider tracing.Provider,
	recorder *tracetest.SpanRecorder,
	name string,
) []sdktrace.ReadOnlySpan {
	t.Helper()

	must.NoError(t, provider.ForceFlush(context.Background()))

	var matched []sdktrace.ReadOnlySpan

	for _, span := range recorder.Ended() {
		if span.Name() == name {
			matched = append(matched, span)
		}
	}

	return matched
}

// statementAttribute reads the query text the span reported, empty if it reported
// none, and checks that the superseded db.statement is not on it.
func statementAttribute(t *testing.T, span sdktrace.ReadOnlySpan) string {
	t.Helper()

	_, legacy := attributeValue(t, span, "db.statement")
	test.False(t, legacy)

	statement, _ := attributeValue(t, span, "db.query.text")

	return statement.AsString()
}

func TestClient_TracesBothSurfaces(T *testing.T) {
	T.Parallel()

	pgtest.Run(T, func(_ context.Context, pg *pgtest.Instance) {
		T.Run("a native pool query is spanned once, under the client's own scope", func(t *testing.T) {
			t.Parallel()

			client, provider, recorder := tracedClient(t, pg.ConnectionString)

			var got int
			must.NoError(t, client.ReadPool().QueryRow(t.Context(), "SELECT 1").Scan(&got))
			test.EqOp(t, 1, got)

			spans := spansNamed(t, provider, recorder, pgxQuerySpanName)
			must.SliceLen(t, 1, spans)
			test.EqOp(t, tracingName, spans[0].InstrumentationScope().Name)
			test.EqOp(t, "SELECT 1", statementAttribute(t, spans[0]))
		})

		T.Run("a native batch is spanned, one event per statement", func(t *testing.T) {
			t.Parallel()

			client, provider, recorder := tracedClient(t, pg.ConnectionString)

			batch := &pgx.Batch{}
			batch.Queue("SELECT 1")
			batch.Queue("SELECT 2")

			must.NoError(t, client.WritePool().SendBatch(t.Context(), batch).Close())

			spans := spansNamed(t, provider, recorder, pgxBatchSpanName)
			must.SliceLen(t, 1, spans)
			test.EqOp(t, tracingName, spans[0].InstrumentationScope().Name)
			test.SliceLen(t, 2, spans[0].Events())
		})

		T.Run("a derived database/sql query is spanned once, by otelsql", func(t *testing.T) {
			t.Parallel()

			client, provider, recorder := tracedClient(t, pg.ConnectionString)

			var got int
			must.NoError(t, client.ReadDB().QueryRowContext(t.Context(), "SELECT 1").Scan(&got))
			test.EqOp(t, 1, got)

			// The pgx tracer sees this statement too — the stdlib driver runs it
			// on the same *pgx.Conn — and must decline to span it.
			spans := spansNamed(t, provider, recorder, pgxQuerySpanName)
			must.SliceLen(t, 1, spans)
			test.EqOp(t, otelsqlScope, spans[0].InstrumentationScope().Name)
		})

		T.Run("a derived exec keeps otelsql's own name and gains nothing else", func(t *testing.T) {
			t.Parallel()

			client, provider, recorder := tracedClient(t, pg.ConnectionString)

			_, err := client.Writer().ExecContext(t.Context(), "SELECT 1")
			must.NoError(t, err)

			test.SliceEmpty(t, spansNamed(t, provider, recorder, pgxQuerySpanName))

			spans := spansNamed(t, provider, recorder, "sql.conn.exec")
			must.SliceLen(t, 1, spans)
			test.EqOp(t, otelsqlScope, spans[0].InstrumentationScope().Name)
		})

		T.Run("a transaction on the derived surface is not doubled", func(t *testing.T) {
			t.Parallel()

			client, provider, recorder := tracedClient(t, pg.ConnectionString)

			must.NoError(t, client.WithTransaction(t.Context(), func(tx database.Tx) error {
				_, err := tx.ExecContext(t.Context(), "SELECT 1")

				return err
			}))

			// BEGIN, the statement, and COMMIT all run as pgx statements on the
			// context BeginTx marked, so none of them reach the native tracer.
			for _, span := range spansNamed(t, provider, recorder, pgxQuerySpanName) {
				test.EqOp(t, otelsqlScope, span.InstrumentationScope().Name)
			}
		})

		T.Run("a prepared statement on the derived surface is not doubled", func(t *testing.T) {
			t.Parallel()

			client, provider, recorder := tracedClient(t, pg.ConnectionString)

			stmt, err := client.ReadDB().PrepareContext(t.Context(), "SELECT 1")
			must.NoError(t, err)
			t.Cleanup(func() { _ = stmt.Close() })

			var got int
			must.NoError(t, stmt.QueryRowContext(t.Context()).Scan(&got))
			test.EqOp(t, 1, got)

			for _, span := range spansNamed(t, provider, recorder, pgxQuerySpanName) {
				test.EqOp(t, otelsqlScope, span.InstrumentationScope().Name)
			}

			// sql.conn.prepare is otelsql's name as well as this package's, which
			// is the point — what must not happen is one of each for the one
			// prepare.
			prepares := spansNamed(t, provider, recorder, pgxPrepareSpanName)
			must.SliceLen(t, 1, prepares)
			test.EqOp(t, otelsqlScope, prepares[0].InstrumentationScope().Name)
		})

		T.Run("a derived database/sql query's span is a child of the caller's", func(t *testing.T) {
			t.Parallel()

			client, provider, recorder := tracedClient(t, pg.ConnectionString)

			ctx, caller := provider.Tracer(t.Name()).Start(t.Context(), "caller")

			var got int
			must.NoError(t, client.Reader().QueryRowContext(ctx, "SELECT 1").Scan(&got))
			caller.End()

			spans := spansNamed(t, provider, recorder, pgxQuerySpanName)
			must.SliceLen(t, 1, spans)
			test.EqOp(t, otelsqlScope, spans[0].InstrumentationScope().Name)
			test.EqOp(t, caller.SpanContext().TraceID(), spans[0].SpanContext().TraceID())
			test.EqOp(t, caller.SpanContext().SpanID(), spans[0].Parent().SpanID())
		})

		T.Run("a native pool query's span is a child of the caller's", func(t *testing.T) {
			t.Parallel()

			client, provider, recorder := tracedClient(t, pg.ConnectionString)

			ctx, caller := provider.Tracer(t.Name()).Start(t.Context(), "caller")

			var got int
			must.NoError(t, client.ReadPool().QueryRow(ctx, "SELECT 1").Scan(&got))
			caller.End()

			spans := spansNamed(t, provider, recorder, pgxQuerySpanName)
			must.SliceLen(t, 1, spans)
			test.EqOp(t, tracingName, spans[0].InstrumentationScope().Name)
			test.EqOp(t, caller.SpanContext().TraceID(), spans[0].SpanContext().TraceID())
			test.EqOp(t, caller.SpanContext().SpanID(), spans[0].Parent().SpanID())
		})

		T.Run("a client that does not log queries puts query text on neither surface's spans", func(t *testing.T) {
			t.Parallel()

			provider, recorder := recordingTracerProvider(t)

			client, err := NewDatabaseClient(
				t.Context(),
				&testClientConfig{connectionString: pg.ConnectionString},
				WithTracerProvider(provider),
			)
			must.NoError(t, err)
			t.Cleanup(func() { _ = client.Close() })

			var got int
			must.NoError(t, client.ReadDB().QueryRowContext(t.Context(), "SELECT 1").Scan(&got))
			must.NoError(t, client.ReadPool().QueryRow(t.Context(), "SELECT 1").Scan(&got))

			batch := &pgx.Batch{}
			batch.Queue("SELECT 1")
			must.NoError(t, client.WritePool().SendBatch(t.Context(), batch).Close())

			must.SliceLen(t, 2, spansNamed(t, provider, recorder, pgxQuerySpanName))
			must.SliceLen(t, 1, spansNamed(t, provider, recorder, pgxBatchSpanName))

			for _, span := range recorder.Ended() {
				test.EqOp(t, "", statementAttribute(t, span))

				for _, event := range span.Events() {
					for _, attr := range event.Attributes {
						test.StrNotContains(t, attr.Value.String(), "SELECT 1")
					}
				}
			}
		})

		T.Run("a client given no tracer provider installs no pgx tracer", func(t *testing.T) {
			t.Parallel()

			client, err := NewDatabaseClient(t.Context(), &testClientConfig{connectionString: pg.ConnectionString})
			must.NoError(t, err)
			t.Cleanup(func() { _ = client.Close() })

			test.Nil(t, client.ReadPool().Config().ConnConfig.Tracer)
		})
	})
}

// TestClient_WithTransaction_Options_Container asks the server what the options did,
// which a mock cannot answer.
func TestClient_WithTransaction_Options_Container(T *testing.T) {
	T.Parallel()

	pgtest.Run(T, func(ctx context.Context, pg *pgtest.Instance) {
		client, err := NewDatabaseClient(ctx, &testClientConfig{connectionString: pg.ConnectionString})
		must.NoError(T, err)
		T.Cleanup(func() { _ = client.Close() })

		_, err = client.Writer().ExecContext(ctx, "CREATE TABLE tx_options (id INT PRIMARY KEY, v INT NOT NULL)")
		must.NoError(T, err)

		show := func(t *testing.T, setting string, opts ...database.TxOption) (got string) {
			t.Helper()

			must.NoError(t, client.WithTransaction(ctx, func(tx database.Tx) error {
				return tx.QueryRowContext(ctx, "SHOW "+setting).Scan(&got)
			}, opts...))

			return got
		}

		T.Run("WithIsolation sets the level", func(t *testing.T) {
			t.Parallel()

			test.EqOp(t, "read committed", show(t, "transaction_isolation"))
			test.EqOp(t, "repeatable read", show(t, "transaction_isolation", database.WithIsolation(sql.LevelRepeatableRead)))
			test.EqOp(t, "serializable", show(t, "transaction_isolation", database.WithIsolation(sql.LevelSerializable)))
			test.EqOp(t, "serializable", show(t, "transaction_isolation", database.ReadOnly(), database.WithIsolation(sql.LevelSerializable)))
		})

		T.Run("a level the driver does not support fails before fn runs", func(t *testing.T) {
			t.Parallel()

			var ran bool

			test.Error(t, client.WithTransaction(ctx, func(database.Tx) error {
				ran = true

				return nil
			}, database.WithIsolation(sql.LevelLinearizable)))
			test.False(t, ran)
		})

		T.Run("ReadOnly rejects a write", func(t *testing.T) {
			t.Parallel()

			txErr := client.WithTransaction(ctx, func(tx database.Tx) error {
				_, execErr := tx.ExecContext(ctx, "INSERT INTO tx_options (id, v) VALUES (100, 0)")

				return execErr
			}, database.ReadOnly())

			pgErr, ok := stderrors.AsType[*pgconn.PgError](txErr)
			must.True(t, ok)
			// read_only_sql_transaction
			test.EqOp(t, "25006", pgErr.Code)
		})

		T.Run("a serialization failure re-runs the whole function at the same level", func(t *testing.T) {
			t.Parallel()

			_, execErr := client.Writer().ExecContext(ctx, "INSERT INTO tx_options (id, v) VALUES (1, 0)")
			must.NoError(t, execErr)

			var levels []string

			must.NoError(t, client.WithTransaction(ctx, func(tx database.Tx) error {
				var (
					level string
					v     int
				)

				if scanErr := tx.QueryRowContext(ctx, "SHOW transaction_isolation").Scan(&level); scanErr != nil {
					return scanErr
				}

				levels = append(levels, level)

				if scanErr := tx.QueryRowContext(ctx, "SELECT v FROM tx_options WHERE id = 1").Scan(&v); scanErr != nil {
					return scanErr
				}

				// Change the row behind the first attempt's snapshot, so that its own
				// update cannot be serialized.
				if len(levels) == 1 {
					if _, otherErr := client.Writer().ExecContext(ctx, "UPDATE tx_options SET v = 10 WHERE id = 1"); otherErr != nil {
						return otherErr
					}
				}

				_, updateErr := tx.ExecContext(ctx, "UPDATE tx_options SET v = $1 WHERE id = 1", v+1)

				return updateErr
			}, database.WithIsolation(sql.LevelSerializable), database.RetryOnConflict(3)))

			test.Eq(t, []string{"serializable", "serializable"}, levels)

			var v int
			must.NoError(t, client.Reader().QueryRowContext(ctx, "SELECT v FROM tx_options WHERE id = 1").Scan(&v))
			test.EqOp(t, 11, v)
		})
	})
}
