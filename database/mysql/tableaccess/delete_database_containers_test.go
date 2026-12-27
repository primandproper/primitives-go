package tableaccess

import (
	"context"
	"database/sql"
	"errors"
	"strings"
	"testing"

	"github.com/primandproper/primitives-go/v3/database"
	"github.com/primandproper/primitives-go/v3/testutils/containers/mysqltest"

	"github.com/shoenig/test"
	"github.com/shoenig/test/must"
	"github.com/testcontainers/testcontainers-go"
)

// deleteDatabaseImages are the servers DeleteDatabase's grant handling is run
// against. They keep the same grant tables and disagree about roles.
var deleteDatabaseImages = []string{defaultMySQLImage, "mysql:8.0"}

// mustExec runs statements as fixture setup.
func mustExec(t *testing.T, ctx context.Context, db *sql.DB, statements ...string) {
	t.Helper()

	for _, statement := range statements {
		_, err := db.ExecContext(ctx, statement)
		must.NoError(t, err, must.Sprintf("running %s", statement))
	}
}

// storedGrantNames lists the rows of both grant tables whose stored database
// name is one of names, as table:user:name.
func storedGrantNames(t *testing.T, ctx context.Context, db *sql.DB, names ...string) []string {
	t.Helper()

	var found []string

	for _, name := range names {
		rows, err := database.ScanAll(ctx, db, "grant",
			`SELECT CONCAT('db:', User, ':', Db) FROM mysql.db WHERE Db = ? `+
				`UNION ALL SELECT CONCAT('tables_priv:', User, ':', Db) FROM mysql.tables_priv WHERE Db = ? `+
				`UNION ALL SELECT CONCAT('columns_priv:', User, ':', Db) FROM mysql.columns_priv WHERE Db = ?`,
			[]any{name, name, name},
			func(row database.Scanner) (string, error) {
				var s string
				err := row.Scan(&s)

				return s, err
			})
		must.NoError(t, err)

		found = append(found, rows...)
	}

	return found
}

// TestManager_DeleteDatabase_removesGrants shares one server per image between
// its cases, which run in turn and each use a database name of their own.
func TestManager_DeleteDatabase_removesGrants(T *testing.T) {
	T.Parallel()

	for _, image := range deleteDatabaseImages {
		T.Run(image, func(t *testing.T) {
			t.Parallel()

			runWithTestMySQLInstance(t, func(ctx context.Context, my *mysqltest.Instance) {
				adminDB := my.Open(t, my.RootConnectionString(t))
				mgr := NewManager(adminDB)

				const password = "a-password"

				must.NoError(t, mgr.CreateUser(ctx, "alice", password))
				must.NoError(t, mgr.CreateUser(ctx, "bob", password))

				t.Run("the old owner has no access to a recreated database", func(t *testing.T) { //nolint:paralleltest // shares the server
					must.NoError(t, mgr.CreateDatabase(ctx, "tenant_1", "alice"))
					mustExec(t, ctx, adminDB, "CREATE TABLE `tenant_1`.`things` (id INT PRIMARY KEY)")
					must.NoError(t, mgr.GrantUserAccessToTable(ctx, "alice", "tenant_1", "things", database.PrivilegeSelect))
					must.SliceLen(t, 2, storedGrantNames(t, ctx, adminDB, "tenant_1", `tenant\_1`))

					must.NoError(t, mgr.DeleteDatabase(ctx, "tenant_1"))
					test.SliceEmpty(t, storedGrantNames(t, ctx, adminDB, "tenant_1", `tenant\_1`))

					must.NoError(t, mgr.CreateDatabase(ctx, "tenant_1", "bob"))
					mustExec(t, ctx, adminDB, "CREATE TABLE `tenant_1`.`things` (id INT PRIMARY KEY)")

					aliceDB := openAs(t, my, "alice", password)

					_, err := aliceDB.ExecContext(ctx, "USE `tenant_1`")
					test.Error(t, err, test.Sprint("the old owner could select the new database"))
					_, err = aliceDB.ExecContext(ctx, "CREATE TABLE `tenant_1`.`mine` (id INT PRIMARY KEY)")
					test.Error(t, err, test.Sprint("the old owner could create a table in the new database"))
					_, err = aliceDB.ExecContext(ctx, "SELECT * FROM `tenant_1`.`things`")
					test.Error(t, err, test.Sprint("the old owner could read a table in the new database"))

					_, err = openAs(t, my, "bob", password).ExecContext(ctx, "CREATE TABLE `tenant_1`.`mine` (id INT PRIMARY KEY)")
					test.NoError(t, err, test.Sprint("the new owner could not use its database"))
				})

				t.Run("grants of every shape go, and other databases' stay", func(t *testing.T) { //nolint:paralleltest // shares the server
					for _, name := range []string{"shape_1", "shapeA1", "Shape_1"} {
						must.NoError(t, mgr.CreateDatabase(ctx, name, "alice"))
						mustExec(t, ctx, adminDB,
							"CREATE TABLE "+quoteForTest(name)+".`things` (id INT PRIMARY KEY, c INT)",
							"CREATE TABLE "+quoteForTest(name)+".`gone` (id INT PRIMARY KEY)",
						)
						must.NoError(t, mgr.GrantUserAccessToTable(ctx, "alice", name, "things", database.PrivilegeSelect))
						must.NoError(t, mgr.GrantUserAccessToTable(ctx, "alice", name, "gone", database.PrivilegeSelect))
					}

					mustExec(t, ctx, adminDB,
						// What CreateDatabase wrote before it escaped the name, and
						// the forms REVOKE ALL PRIVILEGES does not clear alone.
						"GRANT ALL PRIVILEGES ON `shape_1`.* TO 'bob'@'%' WITH GRANT OPTION",
						"GRANT SELECT ON `shape_1`.`things` TO 'bob'@'%' WITH GRANT OPTION",
						"CREATE USER 'carol'@'10.%'",
						"GRANT GRANT OPTION ON `shape_1`.* TO 'carol'@'10.%'",
						"GRANT SELECT (id), UPDATE (c) ON `shape_1`.`things` TO 'carol'@'10.%'",
						"CREATE ROLE 'readers'",
						"GRANT SELECT ON `shape\\_1`.* TO 'readers'",
						"GRANT SELECT ON `shape_1`.`things` TO 'readers'",
						// A grant outlives its table as well.
						"DROP TABLE `shape_1`.`gone`",
					)

					others := []string{`shapeA1`, `Shape\_1`, "Shape_1"}
					before := storedGrantNames(t, ctx, adminDB, others...)
					must.SliceLen(t, 6, before)

					must.NoError(t, mgr.DeleteDatabase(ctx, "shape_1"))

					test.SliceEmpty(t, storedGrantNames(t, ctx, adminDB, "shape_1", `shape\_1`))
					test.Eq(t, before, storedGrantNames(t, ctx, adminDB, others...))
				})

				t.Run("a name full of pattern and quoting syntax", func(t *testing.T) { //nolint:paralleltest // shares the server
					const name = `pct%\d'b`

					must.NoError(t, mgr.CreateDatabase(ctx, name, "alice"))
					mustExec(t, ctx, adminDB, "GRANT ALL PRIVILEGES ON "+quoteForTest(name)+".* TO 'bob'@'%'")
					must.SliceLen(t, 2, storedGrantNames(t, ctx, adminDB, name, `pct\%\\d'b`))

					must.NoError(t, mgr.DeleteDatabase(ctx, name))
					test.SliceEmpty(t, storedGrantNames(t, ctx, adminDB, name, `pct\%\\d'b`))
				})

				t.Run("a name that is another's escaped form leaves the other's grant", func(t *testing.T) { //nolint:paralleltest // shares the server
					must.NoError(t, mgr.CreateDatabase(ctx, "esc_1", "alice"))
					must.NoError(t, mgr.CreateDatabase(ctx, `esc\_1`, "bob"))

					must.NoError(t, mgr.DeleteDatabase(ctx, `esc\_1`))

					test.Eq(t, []string{`db:alice:esc\_1`}, storedGrantNames(t, ctx, adminDB, `esc\_1`, `esc\\\_1`))
				})

				t.Run("a grant left by an earlier drop goes too", func(t *testing.T) { //nolint:paralleltest // shares the server
					must.NoError(t, mgr.CreateDatabase(ctx, "stale", "alice"))
					mustExec(t, ctx, adminDB, "DROP DATABASE `stale`")
					must.SliceLen(t, 1, storedGrantNames(t, ctx, adminDB, "stale"))

					must.NoError(t, mgr.DeleteDatabase(ctx, "stale"))
					test.SliceEmpty(t, storedGrantNames(t, ctx, adminDB, "stale"))
				})
			}, mysqltest.WithImage(image))
		})
	}

	T.Run("a server that lower-cases names", func(t *testing.T) {
		t.Parallel()

		runWithTestMySQLInstance(t, func(ctx context.Context, my *mysqltest.Instance) {
			adminDB := my.Open(t, my.RootConnectionString(t))
			mgr := NewManager(adminDB)

			must.NoError(t, mgr.CreateUser(ctx, "alice", "a-password"))
			must.NoError(t, mgr.CreateDatabase(ctx, "Tenant_1", "alice"))
			mustExec(t, ctx, adminDB,
				"GRANT ALL PRIVILEGES ON `Tenant_1`.* TO 'alice'@'%'",
				"CREATE TABLE `Tenant_1`.`Things` (id INT PRIMARY KEY)",
			)
			must.NoError(t, mgr.GrantUserAccessToTable(ctx, "alice", "Tenant_1", "Things", database.PrivilegeSelect))
			must.SliceLen(t, 3, storedGrantNames(t, ctx, adminDB, "tenant_1", `tenant\_1`))

			must.NoError(t, mgr.DeleteDatabase(ctx, "Tenant_1"))
			test.SliceEmpty(t, storedGrantNames(t, ctx, adminDB, "tenant_1", `tenant\_1`))
		}, mysqltest.WithCustomizers(testcontainers.WithCmdArgs("--lower-case-table-names=1")))
	})
}

// TestManager_DeleteDatabase_partialFailure pins the documented order: a failed
// revoke stops the drop, and a failed drop leaves the grants already gone.
func TestManager_DeleteDatabase_partialFailure(T *testing.T) {
	T.Parallel()

	tests := []struct {
		name       string
		refuse     string
		wantGrants int
	}{
		{name: "a refused revoke leaves the database in place", refuse: "REVOKE ", wantGrants: 1},
		{name: "a refused drop leaves the database without grants", refuse: "DROP DATABASE ", wantGrants: 0},
	}

	for _, tt := range tests {
		T.Run(tt.name, func(t *testing.T) {
			t.Parallel()

			runWithTestMySQLInstance(t, func(ctx context.Context, my *mysqltest.Instance) {
				refused := errors.New("refused by the test")

				// The pool has one connection, so this also shows the grants are
				// read to the end before the first revoke needs it.
				db := openHookedPool(t, my, statementHook{before: func(query string) error {
					if strings.HasPrefix(query, tt.refuse) {
						return refused
					}

					return nil
				}})
				mgr := NewManager(db)

				must.NoError(t, mgr.CreateUser(ctx, "alice", "a-password"))
				must.NoError(t, mgr.CreateDatabase(ctx, "tenant_1", "alice"))

				test.ErrorIs(t, mgr.DeleteDatabase(ctx, "tenant_1"), refused)

				exists, err := mgr.DatabaseExists(ctx, "tenant_1")
				test.NoError(t, err)
				test.True(t, exists)
				test.SliceLen(t, tt.wantGrants, storedGrantNames(t, ctx, db, `tenant\_1`))
			})
		})
	}
}
