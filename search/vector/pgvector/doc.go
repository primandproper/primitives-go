// Package pgvector implements vectorsearch.Index against a PostgreSQL database
// running the pgvector extension. It uses an existing platform/database.Client for
// connection management and otelsql instrumentation.
//
// The table is the caller's. Schema renders its DDL for a migration, and
// NewIndexManager checks that the table exists and matches its Config rather than
// creating it. WithCreateSchema creates it, for tests and local development.
//
// QueryRequest.Filter is rendered to a WHERE clause over the metadata column, with
// every field name and value bound as an argument.
//
// A filtered query is an exact search: it computes the distance of every row the
// filter matches rather than using the HNSW index. The index applies a filter only
// to the candidates it visits, and visits a bounded number of them, so a tenant with
// few rows among many could get a short page, or an empty one, with matching rows
// left in the table. How soon depends on the pgvector version and its settings. The cost
// grows with the table, and an index on the filtered field brings it down to the
// rows that match:
//
//	CREATE INDEX ON docs USING gin ((metadata -> 'tenant_id'));
package pgvector
