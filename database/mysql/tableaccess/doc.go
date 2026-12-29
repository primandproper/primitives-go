/*
Package tableaccess is the MySQL database.Manager: the administrative surface
that creates users and databases and grants table privileges, as distinct from
the query path a database.Client serves.

It is provisioning code. The calls here are the ones a service makes when it
stands up a tenant's database or hands a new user the privileges it needs, not
ones a request handler makes.

# Why there is one of these per dialect

None of this is portable SQL. CREATE USER, GRANT, and the catalog queries that
answer "does this user exist" differ per engine, and — the part that decides the
shape of the code — user names and identifiers cannot travel as bind parameters
at all, because these are utility statements. Every dialect therefore has to
solve credential handling its own way, and its own way is what each of these
packages is.

Here that means the credential never appears in statement text. CREATE USER binds
the name and password into session variables, assembles the statement server-side
with MySQL's own QUOTE, and runs it as a prepared statement, so every string that
goes over the wire is a constant. The point is otelsql: it copies statement text
onto a span attribute when query logging is on, and a directly interpolated
password would ride out to whatever consumes those spans.

MySQL has no transactional DDL to lean on the way the Postgres sibling does, and
session variables and prepared statements outlive the statement that made them,
so the whole sequence pins one connection and cleans both up before returning it
to the pool. The cleanup runs on a context detached from the caller's, under a
short deadline of its own, because a caller's deadline expiring between two
statements is exactly when the session still holds the password and exactly
when the caller's context can no longer reach the server. A cleanup that fails
anyway discards the connection rather than returning it.
Literal quoting done in Go doubles backslashes as well as quotes, which MySQL
needs and standard SQL does not; it assumes the default SQL mode, with
NO_BACKSLASH_ESCAPES off.

# Database names in a GRANT are patterns

In the database name of a database-level GRANT (GRANT ... ON db.*), MySQL reads
`_` and `%` as wildcards, backtick-quoted or not. CreateDatabase grants its owner
the database by escaping them, and the backslash that escapes them, inside the
quotes, so a grant on tenant_1 reaches tenant_1 and not tenantA1. A table-level
GRANT reads its database name literally, and GrantUserAccessToTable does not
escape it. UserCanAccessDatabase matches the name against each stored grant
pattern the way the server does, so it agrees with what the grant actually
reaches.

# Grants made before the escaping

Escaping applies to grants made from now on. A database whose owner was granted
it by an earlier version of CreateDatabase still has the unescaped grant, and
that grant still reaches every database its pattern matches. Nothing in this
package rewrites it; an operator has to. DeleteDatabase does revoke it along with
the database it was made for, so an owner who came to rely on the wildcard to
reach another database needs a grant on that one first.

To find them, list the database-level grants whose stored pattern has an `_` or
`%` that no backslash escapes:

	SELECT User, Host, Db FROM mysql.db WHERE Db REGEXP '(^|[^\\\\])[_%]';

The pattern is spelled for the default SQL mode, where the string literal
halves the backslashes before REGEXP sees them. SHOW GRANTS FOR 'alice'@'%'
answers the same question for one account: an unescaped grant reads
`tenant_1`.*, and an escaped one reads `tenant\_1`.*.

For each row, grant the escaped name first and then revoke the old pattern, so
the owner has access throughout:

	GRANT ALL PRIVILEGES ON `tenant\_1`.* TO 'alice'@'%';
	REVOKE ALL PRIVILEGES ON `tenant_1`.* FROM 'alice'@'%';

REVOKE names the grant exactly as it was written, which here is unescaped. Escape
`\` as `\\` in the GRANT as well, for a name that has one. On MySQL with
partial_revokes on, the server already reads an unescaped wildcard literally,
so the old grants are not over-broad there. Replacing them anyway leaves the
server correct if partial_revokes is ever turned off.

# Dropping a database

MySQL does not remove the grants on a database when it is dropped, so they would
apply to the next database of the same name. DeleteDatabase revokes them, on the
database and on its tables, and only then drops it; its documentation says what a
failure part way leaves. Finding them reads mysql.db and mysql.tables_priv, so
the account a Manager connects as needs SELECT on both, and the right to revoke
what it finds.

# Errors and telemetry

A name already taken comes back wrapping database.ErrUserAlreadyExists, but only
after a read confirms it. MySQL spends one error number on every CREATE USER it
declines to elaborate on, so the number alone is grounds to check rather than a
diagnosis — and a check that itself fails leaves the original error intact rather
than reporting a collision nobody established.

Nothing on a span or in a log here carries a password.
*/
package tableaccess
