package tableaccess

import (
	"context"
	"database/sql"
	"database/sql/driver"
	"errors"
	"fmt"
	"sync"
	"testing"

	"github.com/primandproper/primitives-go/v3/testutils/containers/mysqltest"

	mysqldriver "github.com/go-sql-driver/mysql"
	"github.com/shoenig/test"
	"github.com/shoenig/test/must"
)

// openAs connects to the container as a user a test created, with no database
// selected, so the test can find out what that user can actually do rather
// than what the catalog says about them.
func openAs(t *testing.T, my *mysqltest.Instance, username, password string) *sql.DB {
	t.Helper()

	cfg, err := mysqldriver.ParseDSN(my.RootConnectionString(t))
	must.NoError(t, err)

	cfg.User = username
	cfg.Passwd = password
	cfg.DBName = ""

	return my.Open(t, cfg.FormatDSN())
}

// TestManager_CreateDatabase_grantsOnlyThatDatabase is the case a database-level
// GRANT gets wrong when the name goes in as written: MySQL reads `_` and `%` in
// it as LIKE wildcards, backticks or no backticks, so a grant on tenant_1 is a
// grant on every database whose name that pattern matches. The test logs in as
// the owner and tries, rather than reading the grant tables, because what the
// grant tables say is the thing in question.
func TestManager_CreateDatabase_grantsOnlyThatDatabase(T *testing.T) {
	T.Parallel()

	T.Run("an underscore in the name does not reach a database it matches", func(t *testing.T) {
		t.Parallel()

		runWithTestMySQLInstance(t, func(ctx context.Context, my *mysqltest.Instance) {
			adminDB := my.Open(t, my.RootConnectionString(t, "allowCleartextPasswords=true"))
			mgr := NewManager(adminDB)

			const (
				owner    = "alice"
				password = "alice-password"
			)

			must.NoError(t, mgr.CreateUser(ctx, owner, password))
			must.NoError(t, mgr.CreateDatabase(ctx, "tenant_1", owner))

			// Created separately, by root, with no grant of their own. Each is a
			// name `tenant_1` matches when the underscore is a wildcard.
			for _, decoy := range []string{"tenantA1", "tenant11"} {
				_, err := adminDB.ExecContext(ctx, "CREATE DATABASE "+decoy)
				must.NoError(t, err)
			}

			aliceDB := openAs(t, my, owner, password)

			_, err := aliceDB.ExecContext(ctx, "CREATE TABLE `tenant_1`.`things` (id INT PRIMARY KEY)")
			test.NoError(t, err, test.Sprintf("the owner could not use the database it was granted"))

			for _, decoy := range []string{"tenantA1", "tenant11"} {
				_, err = aliceDB.ExecContext(ctx, fmt.Sprintf("CREATE TABLE %#q.`things` (id INT PRIMARY KEY)", decoy))
				test.Error(t, err, test.Sprintf("the owner of tenant_1 could create a table in %s", decoy))

				canAccess, accessErr := mgr.UserCanAccessDatabase(ctx, owner, decoy)
				test.NoError(t, accessErr)
				test.False(t, canAccess, test.Sprintf("UserCanAccessDatabase reported access to %s", decoy))
			}

			canAccess, err := mgr.UserCanAccessDatabase(ctx, owner, "tenant_1")
			test.NoError(t, err)
			test.True(t, canAccess, test.Sprintf("UserCanAccessDatabase did not see the grant on the escaped name"))
		})
	})

	T.Run("a percent sign and a backslash name only themselves", func(t *testing.T) {
		t.Parallel()

		runWithTestMySQLInstance(t, func(ctx context.Context, my *mysqltest.Instance) {
			adminDB := my.Open(t, my.RootConnectionString(t, "allowCleartextPasswords=true"))
			mgr := NewManager(adminDB)

			const (
				owner    = "bob"
				password = "bob-password"
				dbName   = `pct%\db`
				// `%` absorbs any run and an unescaped `\d` is a literal `d`, so the
				// unescaped pattern matches this and fails to match nothing it should.
				decoy = `pctzz\db`
			)

			must.NoError(t, mgr.CreateUser(ctx, owner, password))
			must.NoError(t, mgr.CreateDatabase(ctx, dbName, owner))

			_, err := adminDB.ExecContext(ctx, "CREATE DATABASE "+quoteForTest(decoy))
			must.NoError(t, err)

			bobDB := openAs(t, my, owner, password)

			_, err = bobDB.ExecContext(ctx, fmt.Sprintf("CREATE TABLE %s.`things` (id INT PRIMARY KEY)", quoteForTest(dbName)))
			test.NoError(t, err, test.Sprintf("the owner could not use the database it was granted"))

			_, err = bobDB.ExecContext(ctx, fmt.Sprintf("CREATE TABLE %s.`things` (id INT PRIMARY KEY)", quoteForTest(decoy)))
			test.Error(t, err, test.Sprintf("the owner of %s could create a table in %s", dbName, decoy))

			canAccess, err := mgr.UserCanAccessDatabase(ctx, owner, dbName)
			test.NoError(t, err)
			test.True(t, canAccess)

			canAccess, err = mgr.UserCanAccessDatabase(ctx, owner, decoy)
			test.NoError(t, err)
			test.False(t, canAccess)
		})
	})
}

// unescapedGrantsQuery is the query doc.go gives operators for finding the
// over-broad grants an earlier CreateDatabase left behind. It is spelled here
// exactly as it is there, so the test below checks the guidance and not a
// paraphrase of it.
const unescapedGrantsQuery = `SELECT User, Host, Db FROM mysql.db WHERE Db REGEXP '(^|[^\\\\])[_%]'`

// TestManager_CreateDatabase_operatorRemediation runs the procedure doc.go
// prescribes for a grant made before CreateDatabase escaped the name: find it,
// grant the escaped name, revoke the old pattern. It checks the guidance does
// what it says, and finds nothing CreateDatabase writes now.
func TestManager_CreateDatabase_operatorRemediation(T *testing.T) {
	T.Parallel()

	T.Run("the documented query and REVOKE and GRANT narrow an old grant", func(t *testing.T) {
		t.Parallel()

		runWithTestMySQLInstance(t, func(ctx context.Context, my *mysqltest.Instance) {
			adminDB := my.Open(t, my.RootConnectionString(t, "allowCleartextPasswords=true"))
			mgr := NewManager(adminDB)

			const (
				owner    = "legacyowner"
				password = "legacy-password"
			)

			must.NoError(t, mgr.CreateUser(ctx, owner, password))

			// What an earlier CreateDatabase did: the name quoted but not escaped.
			for _, name := range []string{"tenant_1", "tenantA1"} {
				_, err := adminDB.ExecContext(ctx, fmt.Sprintf("CREATE DATABASE %#q", name))
				must.NoError(t, err)
			}

			_, err := adminDB.ExecContext(ctx, "GRANT ALL PRIVILEGES ON `tenant_1`.* TO 'legacyowner'@'%'")
			must.NoError(t, err)

			// And one made the current way, which the query must not report.
			must.NoError(t, mgr.CreateDatabase(ctx, "tenant_2", owner))

			found := unescapedGrants(t, ctx, adminDB)
			test.Eq(t, []string{"legacyowner@%:tenant_1"}, found)

			_, err = adminDB.ExecContext(ctx, "GRANT ALL PRIVILEGES ON `tenant\\_1`.* TO 'legacyowner'@'%'")
			must.NoError(t, err)
			_, err = adminDB.ExecContext(ctx, "REVOKE ALL PRIVILEGES ON `tenant_1`.* FROM 'legacyowner'@'%'")
			must.NoError(t, err)

			test.SliceEmpty(t, unescapedGrants(t, ctx, adminDB))

			ownerDB := openAs(t, my, owner, password)

			_, err = ownerDB.ExecContext(ctx, "CREATE TABLE `tenant_1`.`things` (id INT PRIMARY KEY)")
			test.NoError(t, err, test.Sprintf("the owner lost the database it owns"))

			_, err = ownerDB.ExecContext(ctx, "CREATE TABLE `tenantA1`.`things` (id INT PRIMARY KEY)")
			test.Error(t, err, test.Sprintf("the old wildcard grant still reaches tenantA1"))
		})
	})
}

// unescapedGrants runs unescapedGrantsQuery and returns each row as
// user@host:db.
func unescapedGrants(t *testing.T, ctx context.Context, db *sql.DB) []string {
	t.Helper()

	rows, err := db.QueryContext(ctx, unescapedGrantsQuery)
	must.NoError(t, err)

	defer func() { must.NoError(t, rows.Close()) }()

	var found []string

	for rows.Next() {
		var user, host, dbName string
		must.NoError(t, rows.Scan(&user, &host, &dbName))

		found = append(found, user+"@"+host+":"+dbName)
	}

	must.NoError(t, rows.Err())

	return found
}

// quoteForTest backtick-quotes an identifier the way a test spells one in a
// statement of its own: doubling backticks, and nothing else, which is right
// everywhere except the database name of a database-level GRANT.
func quoteForTest(name string) string {
	return "`" + name + "`"
}

// statementHook observes and interferes with the statements a connection runs,
// so a test can stop CreateUser at an exact point in its sequence.
//
// It sees only statements that take no bind arguments: go-sql-driver answers an
// ExecContext with arguments by asking database/sql to prepare instead, and the
// prepared path does not come back through here. Every statement CreateUser
// sends after the first is argument-free, which is all the tests need.
type statementHook struct {
	// before runs ahead of each statement. A non-nil error is returned in place
	// of running it, as though the server had refused it.
	before func(query string) error
	// after runs once a statement has succeeded.
	after func(query string)
}

type hookedConnector struct {
	driver.Connector
	hook statementHook
}

func (c *hookedConnector) Connect(ctx context.Context) (driver.Conn, error) {
	conn, err := c.Connector.Connect(ctx)
	if err != nil {
		return nil, err
	}

	return &hookedConn{Conn: conn, hook: c.hook}, nil
}

type hookedConn struct {
	driver.Conn
	hook statementHook
}

func (c *hookedConn) ExecContext(ctx context.Context, query string, args []driver.NamedValue) (driver.Result, error) {
	if c.hook.before != nil {
		if err := c.hook.before(query); err != nil {
			return nil, err
		}
	}

	result, err := c.Conn.(driver.ExecerContext).ExecContext(ctx, query, args)
	if err == nil && c.hook.after != nil {
		c.hook.after(query)
	}

	return result, err
}

func (c *hookedConn) QueryContext(ctx context.Context, query string, args []driver.NamedValue) (driver.Rows, error) {
	return c.Conn.(driver.QueryerContext).QueryContext(ctx, query, args)
}

func (c *hookedConn) PrepareContext(ctx context.Context, query string) (driver.Stmt, error) {
	return c.Conn.(driver.ConnPrepareContext).PrepareContext(ctx, query)
}

func (c *hookedConn) ResetSession(ctx context.Context) error {
	if resetter, ok := c.Conn.(driver.SessionResetter); ok {
		return resetter.ResetSession(ctx)
	}

	return nil
}

func (c *hookedConn) IsValid() bool {
	validator, ok := c.Conn.(driver.Validator)
	return !ok || validator.IsValid()
}

// openHookedPool opens a root pool of exactly one connection whose statements
// pass through hook. With one connection, whatever borrows after CreateUser
// gets either the connection CreateUser used or the one that replaced it, and
// either way it is the next borrower the property is about.
func openHookedPool(t *testing.T, my *mysqltest.Instance, hook statementHook) *sql.DB {
	t.Helper()

	cfg, err := mysqldriver.ParseDSN(my.RootConnectionString(t, "allowCleartextPasswords=true"))
	must.NoError(t, err)

	connector, err := mysqldriver.NewConnector(cfg)
	must.NoError(t, err)

	db := sql.OpenDB(&hookedConnector{Connector: connector, hook: hook})
	db.SetMaxOpenConns(1)
	db.SetMaxIdleConns(1)
	t.Cleanup(func() { _ = db.Close() })

	must.NoError(t, db.PingContext(t.Context()))

	return db
}

// cancelAfter is a hook that cancels the context CreateUser was given as soon
// as the named statement has succeeded — the moment a deadline expiring between
// two statements would produce, made to happen on demand.
func cancelAfter(statement string, cancel context.CancelFunc) statementHook {
	var once sync.Once

	return statementHook{after: func(query string) {
		if query == statement {
			once.Do(cancel)
		}
	}}
}

// assertNoCredentialOnPool borrows from db as the next caller would and checks
// that nothing CreateUser left on the session is readable or runnable.
func assertNoCredentialOnPool(t *testing.T, ctx context.Context, db *sql.DB) {
	t.Helper()

	var name, password, statement sql.NullString

	must.NoError(t, db.QueryRowContext(ctx,
		`SELECT @tableaccess_cu_username, @tableaccess_cu_password, @tableaccess_cu_sql`,
	).Scan(&name, &password, &statement))

	test.False(t, name.Valid, test.Sprintf("next borrower read the username: %q", name.String))
	test.False(t, password.Valid, test.Sprintf("next borrower read the password: %q", password.String))
	test.False(t, statement.Valid, test.Sprintf("next borrower read the CREATE USER statement: %q", statement.String))

	// A prepared statement is session state too, and this one has the password
	// inlined in it. If it survived, the next borrower could run it.
	_, err := db.ExecContext(ctx, executeCreateUser)
	test.Error(t, err, test.Sprintf("next borrower could still execute the prepared CREATE USER"))

	if myErr, ok := errors.AsType[*mysqldriver.MySQLError](err); ok {
		test.EqOp(t, uint16(unknownStatementHandler), myErr.Number)
	}
}

// unknownStatementHandler is ER_UNKNOWN_STMT_HANDLER: EXECUTE naming a statement
// this session has not prepared.
const unknownStatementHandler = 1243

// TestManager_CreateUser_leavesNoCredentialOnThePool is the cancellation half of
// CreateUser's promise. The sequence pins one pooled connection and fills its
// session with the password; whatever ends the call, the next caller handed that
// connection must find none of it.
func TestManager_CreateUser_leavesNoCredentialOnThePool(T *testing.T) {
	T.Parallel()

	T.Run("cancelled between statements", func(t *testing.T) {
		t.Parallel()

		runWithTestMySQLInstance(t, func(ctx context.Context, my *mysqltest.Instance) {
			callCtx, cancel := context.WithCancel(ctx)
			defer cancel()

			db := openHookedPool(t, my, cancelAfter(buildCreateUserSQL, cancel))

			err := NewManager(db).CreateUser(callCtx, "cancelleduser", "cancelled-password")
			must.Error(t, err)
			test.ErrorIs(t, err, context.Canceled)

			assertNoCredentialOnPool(t, ctx, db)
		})
	})

	T.Run("cancelled once the statement is prepared", func(t *testing.T) {
		t.Parallel()

		runWithTestMySQLInstance(t, func(ctx context.Context, my *mysqltest.Instance) {
			callCtx, cancel := context.WithCancel(ctx)
			defer cancel()

			db := openHookedPool(t, my, cancelAfter(prepareCreateUser, cancel))
			mgr := NewManager(db)

			err := mgr.CreateUser(callCtx, "prepareduser", "prepared-password")
			must.Error(t, err)
			test.ErrorIs(t, err, context.Canceled)

			assertNoCredentialOnPool(t, ctx, db)

			// And the user was not created behind the caller's back by whoever
			// ran the statement left behind.
			exists, err := mgr.UserExists(ctx, "prepareduser")
			test.NoError(t, err)
			test.False(t, exists)
		})
	})

	T.Run("a cleanup the server refuses discards the connection", func(t *testing.T) {
		t.Parallel()

		runWithTestMySQLInstance(t, func(ctx context.Context, my *mysqltest.Instance) {
			var once sync.Once

			db := openHookedPool(t, my, statementHook{before: func(query string) error {
				var err error
				if query == clearCreateUserArgs {
					once.Do(func() { err = errors.New("clear refused") })
				}

				return err
			}})
			mgr := NewManager(db)

			var before int64
			must.NoError(t, db.QueryRowContext(ctx, `SELECT CONNECTION_ID()`).Scan(&before))

			// The user was created; only the cleanup failed, and the connection
			// that still held the password went with it. That is not a failure
			// of CreateUser, and reporting one would send the caller off to
			// retry into a name collision.
			must.NoError(t, mgr.CreateUser(ctx, "uncleareduser", "uncleared-password"))

			exists, err := mgr.UserExists(ctx, "uncleareduser")
			test.NoError(t, err)
			test.True(t, exists)

			var after int64
			must.NoError(t, db.QueryRowContext(ctx, `SELECT CONNECTION_ID()`).Scan(&after))
			test.NotEq(t, before, after, test.Sprintf("the connection whose cleanup failed went back to the pool"))

			assertNoCredentialOnPool(t, ctx, db)
		})
	})
}
