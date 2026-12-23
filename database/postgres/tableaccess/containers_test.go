package tableaccess

import (
	"context"
	"database/sql"
	"errors"
	"fmt"
	"io"
	"net/url"
	"reflect"
	"strings"
	"testing"
	"time"

	"github.com/primandproper/primitives-go/v3/database"
	"github.com/primandproper/primitives-go/v3/testutils/containers/pgtest"

	"github.com/jackc/pgx/v5/pgconn"
	"github.com/shoenig/test"
	"github.com/shoenig/test/must"
)

// stringFields returns every string field of a *pgconn.PgError by name, so an
// assertion over "no field carries the password" covers fields added to the
// struct later rather than only the ones known to quote statement text today.
func stringFields(pgErr *pgconn.PgError) map[string]string {
	fields := map[string]string{}

	value := reflect.ValueOf(pgErr).Elem()
	for i := range value.NumField() {
		if value.Field(i).Kind() == reflect.String {
			fields[value.Type().Field(i).Name] = value.Field(i).String()
		}
	}

	return fields
}

// serverLog returns what the server has written to its log up to now. It writes
// a marker first and waits for it to appear, because the container's log stream
// trails the server, and an assertion that a line is absent proves nothing
// while the line could still be on its way.
func serverLog(t *testing.T, ctx context.Context, pg *pgtest.Instance) string {
	t.Helper()

	if pg.Container == nil {
		t.Skip("the server log is only readable from a container this test started")
	}

	marker := fmt.Sprintf("tableaccess-log-marker-%d", time.Now().UnixNano())

	_, err := pg.DB.ExecContext(ctx, fmt.Sprintf(`DO $$ BEGIN RAISE LOG '%s'; END $$`, marker))
	must.NoError(t, err)

	deadline := time.Now().Add(30 * time.Second)

	for {
		logs, logsErr := pg.Container.Logs(ctx)
		must.NoError(t, logsErr)

		contents, readErr := io.ReadAll(logs)
		must.NoError(t, readErr)
		must.NoError(t, logs.Close())

		if strings.Contains(string(contents), marker) {
			return string(contents)
		}

		must.True(t, time.Now().Before(deadline), must.Sprintf("marker %q never reached the server log", marker))
		time.Sleep(100 * time.Millisecond)
	}
}

// createDuplicate creates username and then asks for it again, returning the
// second attempt's error, which must be the duplicate sentinel.
func createDuplicate(t *testing.T, ctx context.Context, mgr *Manager, username, password string) error {
	t.Helper()

	must.NoError(t, mgr.CreateUser(ctx, username, password))

	err := mgr.CreateUser(ctx, username, password)
	must.Error(t, err)
	test.ErrorIs(t, err, database.ErrUserAlreadyExists)

	return err
}

// TestManager_CreateUser_duplicateCarriesNoPassword covers the expected failure
// of CreateUser — a name already taken — and every place its password could
// ride out with it. Postgres attaches the text of a statement run under EXECUTE
// to an error raised from it, and the statement CREATE USER runs as has the
// password spelled out in it.
//
// secret is a run of characters no quoting scheme alters, so a miss means it is
// not there rather than that it was there in an escaped spelling.
func TestManager_CreateUser_duplicateCarriesNoPassword(T *testing.T) {
	T.Parallel()

	const secret = "s3cret-pr0be-pw"

	T.Run("no field of the returned error carries the password", func(t *testing.T) {
		t.Parallel()

		runWithTestPostgres(t, func(ctx context.Context, pg *pgtest.Instance) {
			err := createDuplicate(t, ctx, NewManager(pg.DB), "dup", secret)

			var pgErr *pgconn.PgError
			must.True(t, errors.As(err, &pgErr))
			test.EqOp(t, duplicateObject, pgErr.Code)

			for field, value := range stringFields(pgErr) {
				test.StrNotContains(t, value, secret, test.Sprintf("PgError.%s carried the password: %q", field, value))
			}

			test.StrNotContains(t, err.Error(), secret)
			test.StrNotContains(t, fmt.Sprintf("%+v", err), secret)
		})
	})

	T.Run("the server log does not carry the password", func(t *testing.T) {
		t.Parallel()

		runWithTestPostgres(t, func(ctx context.Context, pg *pgtest.Instance) {
			// The most a server can log: every statement with its bind
			// parameters, and the statement behind every error. The provisioning
			// role here is a superuser, so CreateUser is allowed to turn the
			// parameter logging and error-statement logging down for itself.
			_, err := pg.DB.ExecContext(ctx, `ALTER SYSTEM SET log_statement = 'all'`)
			must.NoError(t, err)
			_, err = pg.DB.ExecContext(ctx, `SELECT pg_reload_conf()`)
			must.NoError(t, err)

			waitForSetting(t, ctx, pg.DB, "log_statement", "all")

			createDuplicate(t, ctx, NewManager(pg.DB), "loggeddup", secret)

			log := serverLog(t, ctx, pg)

			// The log really was recording statements, CreateUser's included, so
			// the absence below means something.
			test.StrContains(t, log, "tableaccess.create_user_password")
			test.StrContains(t, log, `role "loggeddup" already exists`)

			test.SliceEmpty(t, linesContaining(log, secret), test.Sprintf("server log lines carried the password"))
		})
	})

	T.Run("a role that may not change logging settings leaks nothing either", func(t *testing.T) {
		t.Parallel()

		runWithTestPostgres(t, func(ctx context.Context, pg *pgtest.Instance) {
			// The ordinary deployment: provisioning runs as a role that may
			// create roles and nothing more, so the logging settings stay as the
			// server's owner left them and the error is logged with its statement.
			const provisioner, provisionerPassword = "provisioner", "provisioner-pw"

			_, err := pg.DB.ExecContext(ctx, fmt.Sprintf(`CREATE ROLE %s WITH LOGIN CREATEROLE PASSWORD '%s'`, provisioner, provisionerPassword))
			must.NoError(t, err)

			provisionerDB := pg.Open(t, pg.ConnectionStringFor(t, pg.Database, provisioner, provisionerPassword))

			err = createDuplicate(t, ctx, NewManager(provisionerDB), "unprivdup", secret)

			var pgErr *pgconn.PgError
			must.True(t, errors.As(err, &pgErr))

			for field, value := range stringFields(pgErr) {
				test.StrNotContains(t, value, secret, test.Sprintf("PgError.%s carried the password: %q", field, value))
			}

			log := serverLog(t, ctx, pg)

			test.StrContains(t, log, `role "unprivdup" already exists`)
			test.SliceEmpty(t, linesContaining(log, secret), test.Sprintf("server log lines carried the password"))
		})
	})

	// The pg_roles read keeps the expected failure away from the EXECUTE; this is
	// one that only the EXECUTE can raise. A role without CREATEROLE gets past
	// the read and is refused by CREATE USER itself, so what comes back is the
	// re-raised error, and it must carry no more than the duplicate does.
	T.Run("a CREATE USER the server refuses carries no password", func(t *testing.T) {
		t.Parallel()

		runWithTestPostgres(t, func(ctx context.Context, pg *pgtest.Instance) {
			const nobody, nobodyPassword = "cannotcreate", "cannotcreate-pw"

			_, err := pg.DB.ExecContext(ctx, fmt.Sprintf(`CREATE ROLE %s WITH LOGIN PASSWORD '%s'`, nobody, nobodyPassword))
			must.NoError(t, err)

			nobodyDB := pg.Open(t, pg.ConnectionStringFor(t, pg.Database, nobody, nobodyPassword))

			err = NewManager(nobodyDB).CreateUser(ctx, "refused", secret)
			must.Error(t, err)
			test.False(t, errors.Is(err, database.ErrUserAlreadyExists))

			var pgErr *pgconn.PgError
			must.True(t, errors.As(err, &pgErr))
			test.EqOp(t, insufficientPrivilege, pgErr.Code, test.Sprintf("the re-raise lost the SQLSTATE"))

			for field, value := range stringFields(pgErr) {
				test.StrNotContains(t, value, secret, test.Sprintf("PgError.%s carried the password: %q", field, value))
			}

			log := serverLog(t, ctx, pg)

			test.StrContains(t, log, "permission denied to create role")
			test.SliceEmpty(t, linesContaining(log, secret), test.Sprintf("server log lines carried the password"))
		})
	})
}

// insufficientPrivilege is the SQLSTATE for a statement the role may not run.
const insufficientPrivilege = "42501"

// queryCanceled is the SQLSTATE for a statement cancelled while it ran, by
// statement_timeout or by a client's cancel request.
const queryCanceled = "57014"

// holdRoleCatalog takes a SHARE lock on pg_authid from a transaction of its own
// and returns the function that releases it. SHARE lets readers through, so the
// pg_roles check in CreateUser's DO block passes; it blocks the row insert
// CREATE USER makes, so the call then waits inside the EXECUTE, which is the one
// place the password is spelled out, for as long as the lock is held.
func holdRoleCatalog(t *testing.T, ctx context.Context, db *sql.DB) func() {
	t.Helper()

	tx, err := db.BeginTx(ctx, nil)
	must.NoError(t, err)

	_, err = tx.ExecContext(ctx, `LOCK TABLE pg_catalog.pg_authid IN SHARE MODE`)
	must.NoError(t, err)

	release := func() { _ = tx.Rollback() }
	t.Cleanup(release)

	return release
}

// assertNoPasswordAfterCancel checks a cancelled CreateUser's error and the
// server log for secret. cause is the server's wording for the cancellation,
// and finding it in the log is what shows the cancel really landed in the
// CREATE USER rather than somewhere the password never was.
func assertNoPasswordAfterCancel(t *testing.T, ctx context.Context, pg *pgtest.Instance, err error, secret, cause string) {
	t.Helper()

	must.Error(t, err)

	if pgErr, ok := errors.AsType[*pgconn.PgError](err); ok {
		for field, value := range stringFields(pgErr) {
			test.StrNotContains(t, value, secret, test.Sprintf("PgError.%s carried the password: %q", field, value))
		}
	}

	test.StrNotContains(t, err.Error(), secret)
	test.StrNotContains(t, fmt.Sprintf("%+v", err), secret)

	log := serverLog(t, ctx, pg)

	test.StrContains(t, log, cause)
	test.SliceEmpty(t, linesContaining(log, secret), test.Sprintf("server log lines carried the password"))
}

// lockWaiters counts sessions waiting on a lock inside CreateUser's DO block.
// The pattern matches the block's own text, and the wait_event_type filter
// keeps this query, which contains the same text, from counting itself.
func lockWaiters(t *testing.T, ctx context.Context, db *sql.DB) int {
	t.Helper()

	var waiting int

	must.NoError(t, db.QueryRowContext(ctx,
		`SELECT count(*) FROM pg_stat_activity WHERE wait_event_type = 'Lock' AND query LIKE '%CREATE USER %I%'`,
	).Scan(&waiting))

	return waiting
}

// waitForLockWaiters waits until lockWaiters reports want.
func waitForLockWaiters(t *testing.T, ctx context.Context, db *sql.DB, want int) {
	t.Helper()

	deadline := time.Now().Add(30 * time.Second)

	for lockWaiters(t, ctx, db) != want {
		must.True(t, time.Now().Before(deadline), must.Sprintf("never reached %d CreateUser lock waiters", want))
		time.Sleep(20 * time.Millisecond)
	}
}

// TestManager_CreateUser_cancelledCarriesNoPassword covers the two errors an
// exception handler's OTHERS does not match, which PostgreSQL's documentation
// names as query_canceled and assert_failure. CREATE USER cannot fail an
// assertion, but it can be cancelled, by statement_timeout or by the client,
// and a cancellation raised inside the EXECUTE carries the statement text the
// same way any other error from there does.
func TestManager_CreateUser_cancelledCarriesNoPassword(T *testing.T) {
	T.Parallel()

	const secret = "s3cret-c4ncel-pw"

	T.Run("statement_timeout during CREATE USER", func(t *testing.T) {
		t.Parallel()

		runWithTestPostgres(t, func(ctx context.Context, pg *pgtest.Instance) {
			release := holdRoleCatalog(t, ctx, pg.DB)

			timedDB := pg.Open(t, withRuntimeParam(t, pg.ConnectionString, "statement_timeout", "500"))

			err := NewManager(timedDB).CreateUser(ctx, "timedout", secret)
			release()

			// The re-raise keeps the cancellation's SQLSTATE, so the caller can
			// still tell a timeout from any other failure.
			var pgErr *pgconn.PgError
			must.True(t, errors.As(err, &pgErr), must.Sprintf("not a server error: %v", err))
			test.EqOp(t, queryCanceled, pgErr.Code)

			assertNoPasswordAfterCancel(t, ctx, pg, err, secret, "canceling statement due to statement timeout")

			exists, existsErr := NewManager(pg.DB).UserExists(ctx, "timedout")
			test.NoError(t, existsErr)
			test.False(t, exists)
		})
	})

	T.Run("client cancel during CREATE USER", func(t *testing.T) {
		t.Parallel()

		runWithTestPostgres(t, func(ctx context.Context, pg *pgtest.Instance) {
			release := holdRoleCatalog(t, ctx, pg.DB)

			callerDB := pg.Open(t, pg.ConnectionString)
			callCtx, cancel := context.WithCancel(ctx)
			t.Cleanup(cancel)

			result := make(chan error, 1)
			go func() { result <- NewManager(callerDB).CreateUser(callCtx, "clientcancel", secret) }()

			// Cancel only once the call is waiting on the lock, inside the DO
			// block, so what is cancelled is the CREATE USER itself.
			waitForLockWaiters(t, ctx, pg.DB, 1)

			cancel()
			err := <-result

			// pgx sends the server a cancel request, but database/sql reports
			// the context's error rather than the server's, so the caller sees
			// context.Canceled and no *pgconn.PgError.
			test.ErrorIs(t, err, context.Canceled)

			// The lock is held until the server has acted on the cancel request.
			// Releasing it any earlier would let the CREATE USER finish instead.
			waitForLockWaiters(t, ctx, pg.DB, 0)
			release()

			assertNoPasswordAfterCancel(t, ctx, pg, err, secret, "canceling statement due to user request")

			exists, existsErr := NewManager(pg.DB).UserExists(ctx, "clientcancel")
			test.NoError(t, existsErr)
			test.False(t, exists)
		})
	})
}

// withRuntimeParam adds a server setting to a postgres:// connection string as
// a query parameter, which pgx sends as a startup parameter.
func withRuntimeParam(t *testing.T, connectionString, name, value string) string {
	t.Helper()

	parsed, err := url.Parse(connectionString)
	must.NoError(t, err)

	query := parsed.Query()
	query.Set(name, value)
	parsed.RawQuery = query.Encode()

	return parsed.String()
}

// linesContaining returns the lines of log that contain needle, so a failure
// shows the offending lines rather than the whole server log.
func linesContaining(log, needle string) []string {
	var found []string

	for line := range strings.Lines(log) {
		if strings.Contains(line, needle) {
			found = append(found, line)
		}
	}

	return found
}

// waitForSetting waits until a fresh session reports setting as want, because
// pg_reload_conf only signals the server to reread its configuration.
func waitForSetting(t *testing.T, ctx context.Context, db *sql.DB, setting, want string) {
	t.Helper()

	deadline := time.Now().Add(10 * time.Second)

	for {
		var got string
		must.NoError(t, db.QueryRowContext(ctx, "SHOW "+setting).Scan(&got))

		if got == want {
			return
		}

		must.True(t, time.Now().Before(deadline), must.Sprintf("%s is %q, want %q", setting, got, want))
		time.Sleep(50 * time.Millisecond)
	}
}
