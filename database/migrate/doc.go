/*
Package migrate provides the platform's standard database.Migrator: embedded
SQL migrations with the operational discipline consumers otherwise hand-roll —
an instance-based provider (no global goose state, so parallel tests never
race), and on Postgres and MySQL a lock that serializes concurrently booting
replicas, with probe timeouts tightened so a waiting replica notices the winner
promptly instead of goose's leisurely default. Lock and unlock timeouts are configurable via WithLockTimeout and WithUnlockTimeout.

# Writing a migration

Put plain SQL in a numbered file — 00001_add_users.sql — and embed the
directory. The leading number orders migrations and must be unique. That is the
whole contract: the `-- +goose Up` annotation is inserted for you if you omit
it, so nothing in a routine migration has to name the migration library.

Only Up is ever applied; this package exposes no Down, so a Down section is
inert if present. goose's remaining annotations still work when you need them:
fence a statement whose body contains semicolons (a PL/pgSQL function, a DO
block) between `-- +goose StatementBegin` and `-- +goose StatementEnd`, or the
splitter will tear it apart. New rejects an unfenced dollar-quoted body rather
than let that happen quietly. `-- +goose NO TRANSACTION` and `-- +goose ENVSUB`
also work, and stay above the inserted annotation.

Migrations are read and checked once, when New is called, so a malformed file
fails construction rather than the first Migrate.

# Generated migrations

A platform package that owns a table can render its own DDL, and
WithGeneratedMigration splices that text into the sequence as if it were a file
— so the table is created by your normal migration run instead of by DDL copied
into your repository. outbox/migrations is the first of these. The version stays
yours to pick, because numbering belongs to whoever owns the sequence; a version
a file on disk already uses fails New rather than the first Migrate.

# Locking

Postgres takes a session advisory lock, which leaves nothing behind in the
database. MySQL takes goose's table lock, described below. SQLite, with its
single writer, takes none. WithoutLock turns the lock off for either.

The lock ID is derived from a caller-supplied lock key: deployments
sharing a database serialize on the same key, while schema-isolated parallel
tests pass distinct keys (their schema name) and migrate concurrently instead
of queueing on a global ID.

A schema-per-test harness cannot pass its schema name to WithLockKey, because
the Migrator is usually built before anyone knows which schema a given test
drew. WithSchemaScopedLockKey closes that gap by reading current_schema() off
the connection when Migrate runs — the schema the DSN's search_path resolves to,
and the one the migrations are about to write into:

	m, err := migrate.New(dialect.Postgres, migrations, migrate.WithSchemaScopedLockKey())

Deployments on the default schema all resolve to "public" and go on sharing one
lock; test schemas resolve to themselves and never contend. Without it,
schema-isolated tests queue on one global ID and their parallelism is only
apparent. testutils/containers/pgtest's Instance.Schema is the harness this
exists for. Databases cloned from a template need none of it: advisory locks are
per-database, and the migration ran once into the template.

# The MySQL lock table

MySQL's lock is a row in a table named goose_lock, which goose creates in your
database beside the goose_db_version table it already keeps there. The table
stays after the run, so expect to see it in schema dumps and diffs. No migration
of yours should create or drop it.

It is a lease with a heartbeat. The holder takes the lock for 30 seconds and
renews it every 5 for as long as its migrations run. If the holder dies, nothing
releases the row, and a waiting replica takes over once the lease expires, up to
30 seconds later. The default lock timeout outlasts that; keep it so if you
lower it with WithLockTimeout.

The lock asks three things of the connection that the migrations alone do not:

  - At least two open connections, because goose holds one for the run and the
    lock uses others. Migrate rejects a pool capped at one.
  - parseTime=true in the DSN, which database/config always sets. Migrate
    rejects a connection without it.
  - The same session time zone on every replica, because the lease is written
    and compared in the session's local time.

Wire it through database/config by passing the Migrator to NewDatabase with
RunMigrations enabled, or call Migrate directly with any *sql.DB.
*/
package migrate
