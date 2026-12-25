package tableaccess

import (
	"context"
	"database/sql"
	"database/sql/driver"
	stderrors "errors"
	"fmt"
	"strings"
	"time"

	"github.com/primandproper/primitives-go/v3/database"
	"github.com/primandproper/primitives-go/v3/database/dialect"
	"github.com/primandproper/primitives-go/v3/errors"
	"github.com/primandproper/primitives-go/v3/observability"

	mysqldriver "github.com/go-sql-driver/mysql"
)

// serviceName scopes this package's spans and logger.
const serviceName = "mysql_table_access"

// Span and log attribute keys. Credentials are never among them: CreateUser
// takes a password and nothing here records it, on the span or anywhere else.
const (
	usernameKey  = "table_access.username"
	databaseKey  = "table_access.database"
	schemaKey    = "table_access.schema"
	tableKey     = "table_access.table"
	privilegeKey = "table_access.privilege"
	existsKey    = "table_access.exists"
)

type Privilege string

const (
	PrivilegeSelect     Privilege = "SELECT"
	PrivilegeInsert     Privilege = "INSERT"
	PrivilegeUpdate     Privilege = "UPDATE"
	PrivilegeDelete     Privilege = "DELETE"
	PrivilegeReferences Privilege = "REFERENCES"
	PrivilegeTrigger    Privilege = "TRIGGER"
	PrivilegeConnect    Privilege = "CONNECT"
)

func isValidPrivilege(p Privilege) bool {
	switch p {
	case PrivilegeSelect,
		PrivilegeInsert,
		PrivilegeUpdate,
		PrivilegeDelete,
		PrivilegeReferences,
		PrivilegeTrigger,
		PrivilegeConnect:
		return true
	default:
		return false
	}
}

var _ database.Manager = (*Manager)(nil)

// Manager is the MySQL database.Manager implementation. It is exported,
// and returned by NewManager, so a caller who has chosen MySQL can depend on
// that choice rather than on the interface every dialect's manager shares.
type Manager struct {
	db   *sql.DB
	o11y observability.Observer
}

func NewManager(db *sql.DB, opts ...Option) *Manager {
	o := newOptions(opts)

	return &Manager{
		db:   db,
		o11y: observability.NewObserver(serviceName, o.logger, o.tracerProvider),
	}
}

// quoteLiteral safely wraps a MySQL string literal in single-quotes. MySQL (unlike
// standard SQL) treats backslash as an escape character by default, so a value
// ending in a backslash would otherwise escape the closing quote and break out of
// the literal. Double both backslashes and single-quotes to neutralize that. This
// assumes the default (NO_BACKSLASH_ESCAPES off) SQL mode.
func quoteLiteral(s string) string {
	s = strings.ReplaceAll(s, `\`, `\\`)
	s = strings.ReplaceAll(s, `'`, `''`)
	return `'` + s + `'`
}

// grantWildcardEscaper escapes the characters MySQL reads as pattern syntax in
// the database name of a database-level GRANT: `_` (any one character), `%`
// (any run of them), and `\` itself, the escape that makes either literal and
// that would otherwise swallow the character after it.
var grantWildcardEscaper = strings.NewReplacer(`\`, `\\`, `_`, `\_`, `%`, `\%`)

// grantDatabasePattern renders dbName for the ON clause of a database-level
// GRANT, `GRANT ... ON <here>.* TO ...`.
//
// There, and only there, MySQL reads the name as a LIKE-style pattern, and
// quoting it as an identifier does not change that: the manual's own escape
// example is backtick-quoted. So a grant on tenant_1 written as `tenant_1` is a
// grant on tenantA1, tenant11 and whatever else the pattern matches. Escaping
// the wildcards inside the quotes makes the grant name the one database. A
// server with partial_revokes on reads an escaped wildcard as the literal
// character too, so the escaped form is right with it on or off.
//
// A table-level GRANT reads its database name literally, so this is not for
// GrantUserAccessToTable, which quotes the name as an ordinary identifier.
func grantDatabasePattern(dbName string) string {
	return dialect.MySQL.QuoteIdentifier(grantWildcardEscaper.Replace(dbName))
}

// cleanupTimeout bounds the statements that clear CreateUser's session state.
// They run whatever became of the caller's context, because a deadline that
// expired between two statements is exactly when the session still holds the
// password; the bound is what stops a server that has stopped answering from
// holding the call open forever instead.
const cleanupTimeout = 5 * time.Second

// The statements CreateUser sends, in order. Every one of them is a constant:
// the name and the password arrive as bind parameters on the first and are
// referred to by variable thereafter, so neither is ever spelled out in
// statement text. QUOTE is MySQL's own string-literal quoting — what
// quoteLiteral does here, done server-side where the credential already is.
const (
	bindCreateUserArgs   = `SELECT ?, ? INTO @tableaccess_cu_username, @tableaccess_cu_password`
	buildCreateUserSQL   = `SET @tableaccess_cu_sql = CONCAT('CREATE USER ', QUOTE(@tableaccess_cu_username), '@''%'' IDENTIFIED BY ', QUOTE(@tableaccess_cu_password))`
	prepareCreateUser    = `PREPARE tableaccess_cu FROM @tableaccess_cu_sql`
	executeCreateUser    = `EXECUTE tableaccess_cu`
	deallocateCreateUser = `DEALLOCATE PREPARE tableaccess_cu`
	clearCreateUserArgs  = `SET @tableaccess_cu_username = NULL, @tableaccess_cu_password = NULL, @tableaccess_cu_sql = NULL`
)

// cannotUser is the error MySQL raises when a CREATE USER could not be carried
// out. For a plain CREATE USER that is a name already taken.
//
// It is a coarser instrument than the Postgres twin's SQLSTATE: 42710 means
// duplicate object and nothing else, while MySQL spends this one number on every
// "Operation ... failed for ..." it declines to elaborate on, DROP USER included.
// So it is grounds to go and look rather than the finding itself — see
// duplicateUserError.
const cannotUser = 1396

// duplicateUserError decides what a failed CREATE USER should tell the caller.
//
// The error number alone does not establish a duplicate, so it is not reported
// as one until a read says the name is genuinely taken. Answering on the number
// by itself would hand back "user already exists" for any CREATE USER the server
// refused for a reason it lumped under the same code, which is a diagnosis the
// caller cannot check and will act on.
//
// A failing read leaves the original error alone. It is the one thing actually
// known to have happened, and a read that could not run is not evidence of a
// duplicate — swapping it for the sentinel is how a transient failure ends up
// reported as a name collision.
func (m *Manager) duplicateUserError(ctx context.Context, username string, cause error) error {
	var myErr *mysqldriver.MySQLError
	if !stderrors.As(cause, &myErr) || myErr.Number != cannotUser {
		return cause
	}

	exists, err := m.UserExists(ctx, username)
	if err != nil || !exists {
		return cause
	}

	return errors.Join(database.ErrUserAlreadyExists, cause)
}

// CreateUser creates a user with the given password.
//
// The password never appears in statement text. CREATE USER accepts no bind
// parameters, so the direct spelling has to interpolate the credential into the
// SQL — and otelsql copies statement text onto the db.statement span attribute
// whenever LOG_QUERIES is on, which puts a live credential on a span that may
// well be exported to a third party. Binding the arguments into session
// variables and assembling the statement server-side means every statement that
// goes over the wire is a constant.
//
// Session variables and prepared statements outlive a statement, which is why
// this pins one connection for the whole sequence and cleans both up before
// handing it back to the pool — see releaseCreateUserConn for how that holds
// when the caller's context is cancelled part way. MySQL has no transactional
// DDL to lean on the way the Postgres twin does.
//
// A username already in use comes back wrapping database.ErrUserAlreadyExists,
// which errors/http and errors/grpc map to a conflict rather than a 500. The
// driver's own error is preserved underneath it.
func (m *Manager) CreateUser(ctx context.Context, username, password string) (err error) {
	ctx, op := m.o11y.Begin(ctx, observability.WithValue(usernameKey, username))
	defer op.End()

	conn, err := m.db.Conn(ctx)
	if err != nil {
		return op.Error(err, "acquiring connection for create user")
	}

	var prepared bool

	defer func() {
		err = errors.Join(err, releaseCreateUserConn(ctx, op, conn, prepared))
	}()

	if _, err = conn.ExecContext(ctx, bindCreateUserArgs, username, password); err != nil {
		return op.Error(err, "binding create user arguments")
	}

	if _, err = conn.ExecContext(ctx, buildCreateUserSQL); err != nil {
		return op.Error(err, "building create user statement")
	}

	if _, err = conn.ExecContext(ctx, prepareCreateUser); err != nil {
		return op.Error(err, "preparing create user statement")
	}

	// Set only now that there is something to deallocate: MySQL errors on a
	// handler it never issued, which would turn every earlier failure into two.
	prepared = true

	if _, err = conn.ExecContext(ctx, executeCreateUser); err != nil {
		return op.Error(m.duplicateUserError(ctx, username, err), "creating user")
	}

	return nil
}

// releaseCreateUserConn hands CreateUser's connection back holding no
// credential, however the call ended. A session variable outlives the statement
// that set it, and so does a prepared statement — this one with the password
// inlined in it — so the next caller to borrow the connection could read the one
// and run the other.
//
// The cleanup runs on a context detached from the caller's, under a deadline of
// its own. The caller's context is no use here: once it is cancelled, every
// statement on it fails at once without reaching the server, while the
// connection itself is healthy and would go back to the pool as full as it was.
//
// A cleanup that does not succeed discards the connection instead of returning
// it, and the credential goes with it. That outcome is safe, so it is recorded
// rather than returned: CreateUser may well have created the user by then, and
// an error here would send its caller off to retry into a name collision.
func releaseCreateUserConn(ctx context.Context, op observability.Operation, conn *sql.Conn, prepared bool) error {
	cleanupCtx, cancel := context.WithTimeout(context.WithoutCancel(ctx), cleanupTimeout)
	defer cancel()

	var cleanupErr error

	if prepared {
		if _, err := conn.ExecContext(cleanupCtx, deallocateCreateUser); err != nil {
			cleanupErr = errors.Join(cleanupErr, errors.Wrap(err, "deallocating create user statement"))
		}
	}

	if _, err := conn.ExecContext(cleanupCtx, clearCreateUserArgs); err != nil {
		cleanupErr = errors.Join(cleanupErr, errors.Wrap(err, "clearing create user arguments"))
	}

	if cleanupErr == nil {
		if err := conn.Close(); err != nil {
			return op.Error(err, "releasing create user connection")
		}

		return nil
	}

	// Raw hands over the driver connection and, when the function answers
	// ErrBadConn, closes it rather than returning it to the pool. ErrConnDone
	// means database/sql has already done that, because the failure above was
	// the driver reporting the connection broken.
	if err := conn.Raw(func(any) error { return driver.ErrBadConn }); err != nil &&
		!stderrors.Is(err, driver.ErrBadConn) && !stderrors.Is(err, sql.ErrConnDone) {
		return op.Error(errors.Join(cleanupErr, err), "discarding create user connection after a failed cleanup")
	}

	op.Acknowledge(cleanupErr, "cleaning up create user session, connection discarded")

	return nil
}

func (m *Manager) DeleteUser(ctx context.Context, username string) error {
	ctx, op := m.o11y.Begin(ctx, observability.WithValue(usernameKey, username))
	defer op.End()

	if _, err := m.db.ExecContext(ctx, fmt.Sprintf("DROP USER IF EXISTS %s@'%%'", quoteLiteral(username))); err != nil {
		return op.Error(err, "dropping user")
	}

	return nil
}

func (m *Manager) CreateDatabase(ctx context.Context, dbName, owner string) error {
	ctx, op := m.o11y.Begin(ctx,
		observability.WithValue(databaseKey, dbName),
		observability.WithValue(usernameKey, owner),
	)
	defer op.End()

	if _, err := m.db.ExecContext(ctx, fmt.Sprintf("CREATE DATABASE %s", dialect.MySQL.QuoteIdentifier(dbName))); err != nil {
		return op.Error(err, "creating database")
	}

	// MySQL has no OWNER concept; grant all privileges instead. The name is
	// escaped as well as quoted, because in this one position it is a pattern.
	if _, err := m.db.ExecContext(ctx, fmt.Sprintf(
		"GRANT ALL PRIVILEGES ON %s.* TO %s@'%%'",
		grantDatabasePattern(dbName),
		quoteLiteral(owner),
	)); err != nil {
		return op.Error(err, "granting database privileges to owner")
	}

	return nil
}

func (m *Manager) DeleteDatabase(ctx context.Context, dbName string) error {
	ctx, op := m.o11y.Begin(ctx, observability.WithValue(databaseKey, dbName))
	defer op.End()

	if _, err := m.db.ExecContext(ctx, fmt.Sprintf("DROP DATABASE IF EXISTS %s", dialect.MySQL.QuoteIdentifier(dbName))); err != nil {
		return op.Error(err, "dropping database")
	}

	return nil
}

func (m *Manager) UserExists(ctx context.Context, username string) (bool, error) {
	var exists bool
	err := m.db.QueryRowContext(ctx, `SELECT EXISTS (SELECT 1 FROM mysql.user WHERE User = ? AND Host = '%')`, username).Scan(&exists)
	return exists, err
}

func (m *Manager) DatabaseExists(ctx context.Context, dbName string) (bool, error) {
	ctx, op := m.o11y.Begin(ctx, observability.WithValue(databaseKey, dbName))
	defer op.End()

	var exists bool
	if err := m.db.QueryRowContext(ctx, `SELECT EXISTS (SELECT 1 FROM information_schema.SCHEMATA WHERE SCHEMA_NAME = ?)`, dbName).Scan(&exists); err != nil {
		return false, op.Error(err, "checking whether database exists")
	}

	op.SpanOnly(existsKey, exists)

	return exists, nil
}

// UserCanAccessDatabase reports whether username holds a database-level
// privilege that covers dbName.
//
// A database-level grant is stored as the pattern it was written as, so the
// catalog row for CreateDatabase's grant on tenant_1 reads tenant\_1, and an
// equality test against the name would miss it. The name is matched against
// each stored pattern with LIKE instead, whose wildcards and backslash escape
// are the ones the grant tables use: that finds the escaped grants
// CreateDatabase writes, and it finds an unescaped wildcard grant made some
// other way for each database the wildcard really does reach.
func (m *Manager) UserCanAccessDatabase(ctx context.Context, username, dbName string) (bool, error) {
	ctx, op := m.o11y.Begin(ctx,
		observability.WithValue(usernameKey, username),
		observability.WithValue(databaseKey, dbName),
	)
	defer op.End()

	var count int

	err := m.db.QueryRowContext(ctx,
		`SELECT COUNT(*) FROM information_schema.SCHEMA_PRIVILEGES WHERE GRANTEE = CONCAT('''', ?, '''@''%''') AND ? LIKE TABLE_SCHEMA`,
		username, dbName,
	).Scan(&count)
	if err != nil {
		return false, op.Error(err, "checking whether user can access database")
	}

	return count > 0, nil
}

// GrantUserAccessToTable grants a specific privilege on a table to a user.
func (m *Manager) GrantUserAccessToTable(ctx context.Context, username, schema, table, privilege string) error {
	ctx, op := m.o11y.Begin(ctx,
		observability.WithValue(usernameKey, username),
		observability.WithValue(schemaKey, schema),
		observability.WithValue(tableKey, table),
		observability.WithValue(privilegeKey, privilege),
	)
	defer op.End()

	if !isValidPrivilege(Privilege(privilege)) {
		return op.Error(errors.Newf("invalid privilege: %s", privilege), "granting table access")
	}

	if _, err := m.db.ExecContext(ctx, fmt.Sprintf(
		"GRANT %s ON %s.%s TO %s@'%%'",
		privilege,
		dialect.MySQL.QuoteIdentifier(schema),
		dialect.MySQL.QuoteIdentifier(table),
		quoteLiteral(username),
	)); err != nil {
		return op.Error(err, "granting table access")
	}

	return nil
}
