package database

import "context"

// Privilege is what a grant confers. The constants cover every kind of object a
// privilege applies to, and which of them one object accepts depends on the kind
// and the dialect: a Manager refuses one that does not apply before sending
// anything to the database.
type Privilege string

const (
	// PrivilegeSelect applies to tables.
	PrivilegeSelect Privilege = "SELECT"
	// PrivilegeInsert applies to tables.
	PrivilegeInsert Privilege = "INSERT"
	// PrivilegeUpdate applies to tables.
	PrivilegeUpdate Privilege = "UPDATE"
	// PrivilegeDelete applies to tables.
	PrivilegeDelete Privilege = "DELETE"
	// PrivilegeTruncate applies to tables, on Postgres only. MySQL has no such
	// privilege.
	PrivilegeTruncate Privilege = "TRUNCATE"
	// PrivilegeReferences applies to tables.
	PrivilegeReferences Privilege = "REFERENCES"
	// PrivilegeTrigger applies to tables.
	PrivilegeTrigger Privilege = "TRIGGER"
	// PrivilegeConnect applies to databases, on Postgres only, so no table grant
	// accepts it.
	PrivilegeConnect Privilege = "CONNECT"
)

type Manager interface {
	CreateUser(ctx context.Context, username, password string) error
	DeleteUser(ctx context.Context, username string) error

	CreateDatabase(ctx context.Context, dbName, owner string) error
	DeleteDatabase(ctx context.Context, dbName string) error

	UserExists(ctx context.Context, username string) (bool, error)
	DatabaseExists(ctx context.Context, dbName string) (bool, error)

	// GrantUserAccessToTable grants privilege on one table to username. A privilege
	// the dialect does not grant on tables is refused without reaching the database.
	GrantUserAccessToTable(ctx context.Context, username, schema, table string, privilege Privilege) error
	UserCanAccessDatabase(ctx context.Context, username, dbName string) (bool, error)
}
