/*
Package tableaccess is the PostgreSQL database.Manager: the administrative
surface that creates roles and databases and grants table privileges, as
distinct from the query path a database.Client serves.

It is provisioning code. The calls here are the ones a service makes when it
stands up a tenant's database or hands a new role the privileges it needs, not
ones a request handler makes.

# Why there is one of these per dialect

None of this is portable SQL. CREATE USER, GRANT, and the catalog queries that
answer "does this role exist" differ per engine, and — the part that decides the
shape of the code — identifiers and role names cannot travel as bind parameters
at all, because these are utility statements. Every dialect therefore has to
solve credential handling its own way, and its own way is what each of these
packages is.

Here that means the credential never appears in statement text. CREATE USER runs
inside a transaction that first stashes the name and password in
transaction-local settings as bind parameters, then executes a constant DO block
which reads them back and lets the server apply its own identifier and literal
quoting. The point is otelsql: it copies statement text onto a span attribute
when query logging is on, and a directly interpolated password would ride out to
whatever consumes those spans. set_config's local flag scopes the settings to the
transaction, so nothing survives on the pooled connection for the next caller to
read.

Where a name is interpolated rather than bound — DROP USER, CREATE DATABASE,
GRANT — it goes through the dialect's identifier quoting, and the privilege name
is checked against the ones PostgreSQL grants on a table rather than passed through.

A name already taken comes back wrapping database.ErrUserAlreadyExists,
recognized by the SQLSTATE Postgres raises for a duplicate object, so errors/http
and errors/grpc render it as a conflict rather than a 500. The driver's error
stays underneath it.

# Errors and the server log

The one statement that does spell the password out is the CREATE USER the DO
block runs under EXECUTE, and Postgres quotes a statement run that way in the
context of any error raised from it — in PgError.Where, and on the CONTEXT line
of the server log. So no error leaves that EXECUTE as raised. The block reads
pg_roles first and raises "already exists" itself, before the EXECUTE runs. It
re-raises whatever the EXECUTE does raise with only its SQLSTATE and message.
The handler names query_canceled and assert_failure alongside OTHERS, because
OTHERS matches neither, and a statement_timeout or a client cancel landing in
the CREATE USER is a query_canceled. A statement_timeout still reaches the
caller as SQLSTATE 57014, and a client cancel as context.Canceled. The one thing no handler can trap is a FATAL that ends the
session mid-statement, such as pg_terminate_backend, and its server log entry
can still carry the statement. CreateUser also clears Where and InternalQuery
on any *pgconn.PgError it returns, since an error tracker or a JSON dump
serializes every field.

What remains in the log is the statement text: with log_min_error_statement at
its default, a failed CreateUser logs the DO block on a STATEMENT line. That
text is constant and carries no password. Bind parameters are a different
matter: a server with log_statement set to all logs the parameters of every
statement, the password among them. CreateUser therefore first sets, for its own
transaction, log_parameter_max_length and log_parameter_max_length_on_error to
0 and log_min_error_statement to panic. Those are superuser settings unless SET
on them has been granted, and where the provisioning role may not change them
the attempt is skipped and the server's logging applies as configured: such a
role on a server logging every statement with its parameters still writes the
password to that log, and no SQL a client sends can prevent it.

Nothing on a span or in an error here carries a password.
*/
package tableaccess
