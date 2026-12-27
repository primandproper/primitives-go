package mysql

import (
	"context"
	"database/sql"
	stderrors "errors"
	"time"

	"github.com/primandproper/primitives-go/v3/database"
	"github.com/primandproper/primitives-go/v3/database/dialect"
	"github.com/primandproper/primitives-go/v3/database/internal/sqlclient"
	"github.com/primandproper/primitives-go/v3/errors"
	"github.com/primandproper/primitives-go/v3/internal/teardown"
	"github.com/primandproper/primitives-go/v3/observability"
	"github.com/primandproper/primitives-go/v3/observability/tracing"

	"github.com/XSAM/otelsql"
	mysqldriver "github.com/go-sql-driver/mysql"
	"go.opentelemetry.io/otel/attribute"
	semconv "go.opentelemetry.io/otel/semconv/v1.26.0"
)

const (
	tracingName = "db_client"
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

	_, op := o11y.Begin(ctx)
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

	op.Set("db.system", "mysql").
		Set("db.read_configured", readConnStr != "").
		Set("db.write_configured", writeConnStr != "")

	if readConnStr != "" {
		readDB, err = connect(readConnStr, cfg, otelsqlOpts)
		if err != nil {
			return nil, errors.Wrap(err, "connecting to read mysql database")
		}
	}

	if writeConnStr != "" {
		writeDB, err = connect(writeConnStr, cfg, otelsqlOpts)
		if err != nil {
			// Don't leak the read side when the write side fails to construct —
			// the same fix postgres already carries.
			return nil, sqlclient.ClosePools(errors.Wrap(err, "connecting to write mysql database"), readDB, nil)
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
		writeDB = readDB
	}

	if o.metricsProvider != nil {
		// Both pools are open by this point, so every failure path below has to
		// close them; returning early here leaked a fully-connected pool pair.
		if _, err = otelsql.RegisterDBStatsMetrics(readDB, otelsql.WithAttributes(semconv.DBSystemMySQL)); err != nil {
			return nil, sqlclient.ClosePools(errors.Wrap(err, "registering readDB stats metrics"), readDB, writeDB)
		}

		if readDB != writeDB {
			if _, err = otelsql.RegisterDBStatsMetrics(writeDB, otelsql.WithAttributes(semconv.DBSystemMySQL)); err != nil {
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

func connect(connStr string, cfg database.ClientConfig, opts []otelsql.Option) (*sql.DB, error) {
	db, err := otelsql.Open("mysql", connStr, opts...)
	if err != nil {
		return nil, errors.Wrap(err, "connecting to mysql database")
	}

	db.SetMaxIdleConns(cfg.GetMaxIdleConns())
	db.SetMaxOpenConns(cfg.GetMaxOpenConns())
	db.SetConnMaxLifetime(cfg.GetConnMaxLifetime())

	return db, nil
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
// dialect.MySQL.
func (*Client) Dialect() dialect.Dialect {
	return dialect.MySQL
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
func (q *Client) WithTransaction(ctx context.Context, fn func(tx database.Tx) error, opts ...database.TxOption) error {
	return sqlclient.WithTransaction(ctx, q.o11y, q.readDB, q.writeDB, q.RollbackTransaction, isRetryableConflict, fn, opts...)
}

// errLockDeadlock is ER_LOCK_DEADLOCK: InnoDB found a lock cycle and rolled this
// transaction back as the victim.
const errLockDeadlock = 1213

// isRetryableConflict reports whether err is a conflict database.RetryOnConflict
// re-runs a transaction for. It is 1213 alone, and each neighbor is out for a
// reason:
//
//   - 1213 is in. The engine has already rolled the whole transaction back, so
//     starting over from nothing is the only move there is, and the other side
//     of the cycle has been let through to finish.
//   - 1205, lock wait timeout, says "try restarting transaction" too, and is out.
//     It arrives after innodb_lock_wait_timeout, 50 seconds by default, so a
//     retry spends a second full wait behind a lock nobody has released.
//   - 1020, record changed since last read, is out. Only MariaDB raises it, under
//     REPEATABLE READ, and stock MySQL is what this client is tested against.
func isRetryableConflict(err error) bool {
	mysqlErr, ok := stderrors.AsType[*mysqldriver.MySQLError](err)

	return ok && mysqlErr.Number == errLockDeadlock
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
