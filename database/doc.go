/*
Package database provides interface abstractions for interacting with relational data stores

# Upgrading from v2

The telemetry the postgres, mysql and sqlite clients emit follows OpenTelemetry's
stable database conventions, and only those. Two names changed:

  - Query text on a span, recorded when LogQueries is on, is db.query.text. It
    was db.statement.
  - Statement latency is the db.client.operation.duration histogram, in seconds.
    It was db.sql.latency, in milliseconds. Its method attribute is now
    db.operation.name, and its status attribute is gone: a failed call carries
    error.type instead, and a successful one carries neither.

Move dashboards and alerts to the new names as part of the upgrade.
OTEL_SEMCONV_STABILITY_OPT_IN no longer affects database telemetry, so there is
no setting that emits the old names, or both. A deployment still on v2 can set it
to database/dup to emit both, move its dashboards, and then upgrade. The
db.sql.connection.* pool metrics keep their names.
*/
package database
