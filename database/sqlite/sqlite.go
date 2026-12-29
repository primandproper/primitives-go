package sqlite

import (
	"context"
	"database/sql"
	"database/sql/driver"
	"net/url"
	"strconv"
	"strings"
	"time"

	"github.com/primandproper/primitives-go/v3/database"
	"github.com/primandproper/primitives-go/v3/database/dialect"
	"github.com/primandproper/primitives-go/v3/database/internal/sqlclient"
	"github.com/primandproper/primitives-go/v3/errors"
	"github.com/primandproper/primitives-go/v3/internal/teardown"
	"github.com/primandproper/primitives-go/v3/observability"
	"github.com/primandproper/primitives-go/v3/observability/tracing"

	"github.com/XSAM/otelsql"
	"go.opentelemetry.io/otel/attribute"
	semconv "go.opentelemetry.io/otel/semconv/v1.26.0"
	_ "modernc.org/sqlite"
)

const (
	tracingName = "db_client"

	// busyTimeout is how long a connection waits for another's write lock before
	// failing with SQLITE_BUSY. SQLite's own default is not to wait at all. A DSN
	// that sets busy_timeout itself keeps what it says.
	busyTimeout = 5 * time.Second
)

// Client is the primary database querying client.
type Client struct {
	o11y     observability.Observer
	config   database.ClientConfig
	timeFunc func() time.Time
	readDB   *sql.DB
	writeDB  *sql.DB
	closing  teardown.Once
}

var (
	_ database.Client    = (*Client)(nil)
	_ database.RawAccess = (*Client)(nil)
)

// NewDatabaseClient provides a new DataManager client.
// If a metrics provider is supplied via WithMetricsProvider, the DB driver will
// use it to emit the db.client.operation.duration histogram, in seconds, and the
// db.sql.connection.* pool metrics.
func NewDatabaseClient(ctx context.Context, cfg database.ClientConfig, opts ...Option) (*Client, error) {
	o := newOptions(opts)
	o11y := observability.NewObserver(tracingName, o.logger, o.tracerProvider)

	ctx, op := o11y.Begin(ctx)
	defer op.End()

	otelsqlOpts := []otelsql.Option{
		otelsql.WithAttributes(
			attribute.KeyValue{
				Key:   semconv.ServiceNameKey,
				Value: attribute.StringValue("database"),
			},
		),
		// otelsql otherwise resolves the global provider, which would send the
		// query spans somewhere other than the provider this client was given,
		// and would give a client built with none spans it never asked for.
		otelsql.WithTracerProvider(tracing.EnsureTracerProvider(o.tracerProvider)),
	}
	if o.metricsProvider != nil {
		otelsqlOpts = append(otelsqlOpts, otelsql.WithMeterProvider(o.metricsProvider.MeterProvider()))
	}

	// Gate raw SQL text on spans behind the config's LogQueries flag. When the
	// config opts out (the default), suppress db.query.text so query text is not
	// leaked into traces.
	if !cfg.GetLogQueries() {
		otelsqlOpts = append(otelsqlOpts, otelsql.WithSpanOptions(otelsql.SpanOptions{DisableQuery: true}))
	}

	var readDB, writeDB *sql.DB
	var err error

	readConnStr := cfg.GetReadConnectionString()
	writeConnStr := cfg.GetWriteConnectionString()

	op.Set("db.system", "sqlite").
		Set("db.read_configured", readConnStr != "").
		Set("db.write_configured", writeConnStr != "")

	if readConnStr != "" {
		readDB, err = connect(ctx, readConnStr, cfg, otelsqlOpts, false)
		if err != nil {
			return nil, errors.Wrap(err, "connecting to read sqlite database")
		}
	}

	if writeConnStr != "" {
		writeDB, err = connect(ctx, writeConnStr, cfg, otelsqlOpts, true)
		if err != nil {
			// Don't leak the read side when the write side fails to construct —
			// the same fix postgres already carries.
			return nil, sqlclient.ClosePools(errors.Wrap(err, "connecting to write sqlite database"), readDB, nil)
		}
	}

	// Fall back: if only one connection is configured, use it for both.
	if readDB == nil && writeDB == nil {
		return nil, errors.New("at least one of read or write connection string must be provided")
	}
	if readDB == nil {
		readDB = writeDB
	}
	if writeDB == nil {
		// The read handle is about to serve writes too, and it was opened without
		// the single-writer cap — SQLite admits one writer at a time, so a read
		// pool sized for concurrency hands out N connections that then contend and
		// fail with SQLITE_BUSY. Apply the cap the writer path would have.
		readDB.SetMaxOpenConns(1)
		writeDB = readDB
	}

	if o.metricsProvider != nil {
		// Both pools are open by this point, so every failure path below has to
		// close them; returning early here leaked a fully-connected pool pair.
		if _, err = otelsql.RegisterDBStatsMetrics(readDB, otelsql.WithAttributes(semconv.DBSystemSqlite)); err != nil {
			return nil, sqlclient.ClosePools(errors.Wrap(err, "registering readDB stats metrics"), readDB, writeDB)
		}

		if readDB != writeDB {
			if _, err = otelsql.RegisterDBStatsMetrics(writeDB, otelsql.WithAttributes(semconv.DBSystemSqlite)); err != nil {
				return nil, sqlclient.ClosePools(errors.Wrap(err, "registering writeDB stats metrics"), readDB, writeDB)
			}
		}
	}

	c := &Client{
		readDB:   readDB,
		writeDB:  writeDB,
		config:   cfg,
		o11y:     o11y,
		timeFunc: time.Now,
	}

	return c, nil
}

func connect(ctx context.Context, connStr string, cfg database.ClientConfig, opts []otelsql.Option, isWriter bool) (*sql.DB, error) {
	// A private in-memory database is broken under this read/write pool
	// architecture: each connection modernc.org/sqlite opens gets its own separate
	// database, so writes vanish between statements. Reject it up front rather than
	// failing mysteriously at query time; a shared-cache DSN (cache=shared) is fine.
	if isUnsafeMemorySQLiteDSN(connStr) {
		return nil, errors.New("in-memory sqlite databases are not supported without cache=shared: each pooled connection would get its own private database; use a file path or a shared-cache DSN")
	}

	// foreign_keys is a per-connection setting: a one-off PRAGMA on the pool only reaches
	// the single connection that served it, leaving every other pooled/recycled conn with
	// enforcement off. Setting it in the DSN makes modernc.org/sqlite apply it on every
	// connection it opens.
	dsn := withSQLitePragma(connStr, "foreign_keys(1)")

	// busy_timeout is per-connection too. It is for file databases: shared-cache
	// connections contend on table locks, which it does not govern.
	inMemory := isMemorySQLiteDSN(connStr)
	if !inMemory && !setsBusyTimeout(connStr) {
		dsn = withSQLitePragma(dsn, "busy_timeout("+strconv.FormatInt(busyTimeout.Milliseconds(), 10)+")")
	}

	db, err := otelsql.Open("sqlite", dsn, opts...)
	if err != nil {
		return nil, errors.Wrap(err, "connecting to sqlite database")
	}

	if err = enableWALOrClose(ctx, db); err != nil {
		return nil, err
	}

	if isWriter {
		// SQLite allows only one writer at a time.
		db.SetMaxOpenConns(1)
	} else {
		db.SetMaxOpenConns(cfg.GetMaxOpenConns())
	}

	// A shared in-memory database is destroyed when its last connection closes, so
	// the limits that close idle or old connections would wipe it. Left alone,
	// database/sql never retires a connection for its age and keeps idle ones.
	if !inMemory {
		db.SetMaxIdleConns(cfg.GetMaxIdleConns())
		db.SetConnMaxLifetime(cfg.GetConnMaxLifetime())
	}

	return db, nil
}

// enableWALOrClose puts the database in WAL mode, closing db if that fails.
// journal_mode=WAL is persisted in the database file, so setting it once is
// sufficient.
func enableWALOrClose(ctx context.Context, db *sql.DB) error {
	_, err := db.ExecContext(ctx, "PRAGMA journal_mode=WAL")
	if err == nil {
		return nil
	}

	err = errors.Wrap(err, "enabling WAL mode")
	if closeErr := db.Close(); closeErr != nil {
		err = errors.Join(err, errors.Wrap(closeErr, "closing sqlite database"))
	}

	return err
}

// isMemorySQLiteDSN reports whether a DSN designates an in-memory database
// (":memory:" or "mode=memory"), shared or not.
func isMemorySQLiteDSN(dsn string) bool {
	lower := strings.ToLower(dsn)

	return strings.Contains(lower, ":memory:") || strings.Contains(lower, "mode=memory")
}

// isUnsafeMemorySQLiteDSN reports whether a DSN designates an in-memory database
// without a shared cache. Such a database is per-connection, which the
// multi-connection read/write pools here cannot use.
func isUnsafeMemorySQLiteDSN(dsn string) bool {
	return isMemorySQLiteDSN(dsn) && !strings.Contains(strings.ToLower(dsn), "cache=shared")
}

// setsBusyTimeout reports whether a DSN already sets busy_timeout, in any of the
// spellings modernc.org/sqlite accepts.
func setsBusyTimeout(dsn string) bool {
	_, query, _ := strings.Cut(dsn, "?")

	params, err := url.ParseQuery(query)
	if err != nil {
		// The driver parses the query the same way and reports the failure when it
		// opens a connection.
		return false
	}

	if params.Has("_busy_timeout") || params.Has("_timeout") {
		return true
	}

	for _, pragma := range params["_pragma"] {
		if strings.HasPrefix(strings.ToLower(strings.TrimSpace(pragma)), "busy_timeout") {
			return true
		}
	}

	return false
}

// withSQLitePragma appends a modernc.org/sqlite `_pragma=` query parameter to a DSN,
// which the driver applies to every connection it opens.
func withSQLitePragma(dsn, pragma string) string {
	sep := "?"
	if strings.Contains(dsn, "?") {
		sep = "&"
	}

	return dsn + sep + "_pragma=" + pragma
}

// ReadDB provides the database object.
func (q *Client) ReadDB() *sql.DB {
	return q.readDB
}

// WriteDB provides the database object. It satisfies database.RawAccess; prefer Writer
// and WithTransaction on the Client interface.
func (q *Client) WriteDB() *sql.DB {
	return q.writeDB
}

// Dialect reports the SQL dialect this client speaks, which is always
// dialect.SQLite.
func (*Client) Dialect() dialect.Dialect {
	return dialect.SQLite
}

// Reader returns a non-transactional executor for the read database.
func (q *Client) Reader() database.SQLQueryExecutor {
	return q.readDB
}

// Writer returns a non-transactional executor for the write database.
func (q *Client) Writer() database.SQLQueryExecutor {
	return q.writeDB
}

// WithTransaction runs fn inside a transaction configured by opts, committing on a nil
// return and rolling back on error or panic. It runs on the write database, or on the
// read database given database.ReadOnly. See database.RunInTransaction.
//
// SQLite has one writer, so there is no conflict for database.RetryOnConflict to
// retry: it is accepted and runs fn once. Its transactions are always serializable,
// so database.WithIsolation is accepted and changes nothing.
func (q *Client) WithTransaction(ctx context.Context, fn func(tx database.Tx) error, opts ...database.TxOption) error {
	if database.NewTxConfig(opts...).ReadOnly {
		return q.withReadOnlyTransaction(ctx, fn, opts...)
	}

	return sqlclient.WithTransaction(ctx, q.o11y, q.readDB, q.writeDB, q.RollbackTransaction, nil, fn, opts...)
}

// withReadOnlyTransaction runs a database.ReadOnly transaction. The driver accepts
// sql.TxOptions.ReadOnly and then permits writes anyway, so what refuses them is
// SQLite's query_only pragma. That is a setting of the connection rather than of the
// transaction, which is why this pins one and restores it before the pool gets it back.
func (q *Client) withReadOnlyTransaction(ctx context.Context, fn func(tx database.Tx) error, opts ...database.TxOption) (err error) {
	ctx, op := q.o11y.Begin(ctx)
	defer op.End()

	conn, err := q.readDB.Conn(ctx)
	if err != nil {
		return op.Error(err, "acquiring connection for read-only transaction")
	}

	// changed is whether query_only was turned on here. A DSN may have made every
	// connection in the pool query_only already, and those have to stay so.
	var alreadyReadOnly, changed bool

	defer func() {
		if releaseErr := releaseReadOnlyConn(ctx, op, conn, changed); releaseErr != nil {
			err = errors.Join(err, releaseErr)
		}
	}()

	if err = conn.QueryRowContext(ctx, "PRAGMA query_only").Scan(&alreadyReadOnly); err != nil {
		return op.Error(err, "reading query_only")
	}

	if !alreadyReadOnly {
		changed = true

		if _, err = conn.ExecContext(ctx, "PRAGMA query_only = ON"); err != nil {
			return op.Error(err, "making connection read-only")
		}
	}

	return sqlclient.WithTransaction(ctx, q.o11y, conn, conn, q.RollbackTransaction, nil, fn, opts...)
}

// releaseReadOnlyConn returns conn to the pool, turning query_only back off first when
// restore says this package turned it on. It runs on a context detached from the caller's,
// which may be what ended the transaction. A connection that cannot be restored is
// discarded, so no later caller is handed one that refuses its writes.
func releaseReadOnlyConn(ctx context.Context, op observability.Operation, conn *sql.Conn, restore bool) error {
	if restore {
		restoreCtx, cancel := context.WithTimeout(context.WithoutCancel(ctx), busyTimeout)
		defer cancel()

		if _, err := conn.ExecContext(restoreCtx, "PRAGMA query_only = OFF"); err != nil {
			op.Acknowledge(err, "restoring connection after read-only transaction, connection discarded")

			// Raw closes the connection rather than pooling it when its function
			// answers ErrBadConn. ErrConnDone means database/sql already has.
			if err = conn.Raw(func(any) error { return driver.ErrBadConn }); err != nil &&
				!errors.Is(err, driver.ErrBadConn) && !errors.Is(err, sql.ErrConnDone) {
				return op.Error(err, "discarding connection after read-only transaction")
			}

			return nil
		}
	}

	if err := conn.Close(); err != nil {
		return op.Error(err, "releasing connection after read-only transaction")
	}

	return nil
}

// Close closes the database connection.
func (q *Client) Close() error {
	return q.Shutdown(context.Background())
}

// Shutdown is Close under the name a do container calls, and it
// stops waiting when ctx is done. The two share one release: whichever is called
// first performs it, and both report how it went.
func (q *Client) Shutdown(ctx context.Context) error {
	return q.closing.Do(ctx, func() error {
		return sqlclient.Close(q.o11y, q.readDB, q.writeDB)
	})
}

// IsReady returns whether the database is ready for the querier.
func (q *Client) IsReady(ctx context.Context) bool {
	ctx, op := q.o11y.Begin(ctx)
	defer op.End()

	return sqlclient.IsReady(ctx, op, q.config, q.readDB, q.writeDB)
}

// CurrentTime reads the clock this client was built with.
func (q *Client) CurrentTime() time.Time {
	if q == nil {
		return sqlclient.Now(nil)
	}

	return sqlclient.Now(q.timeFunc)
}

// RollbackTransaction rolls tx back, recording a failure on a span rather than
// returning it.
func (q *Client) RollbackTransaction(ctx context.Context, tx database.SQLQueryExecutorAndTransactionManager) {
	sqlclient.RollbackTransaction(ctx, q.o11y, tx)
}
