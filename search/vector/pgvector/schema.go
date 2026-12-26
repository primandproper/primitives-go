package pgvector

import (
	"context"
	"database/sql"
	"fmt"
	"slices"
	"strings"

	"github.com/primandproper/primitives-go/v3/database"
	"github.com/primandproper/primitives-go/v3/database/ddl"
	"github.com/primandproper/primitives-go/v3/database/dialect"
	platformerrors "github.com/primandproper/primitives-go/v3/errors"
	"github.com/primandproper/primitives-go/v3/observability"
	vectorsearch "github.com/primandproper/primitives-go/v3/search/vector"
)

// ErrSchemaMissing indicates the database has no table by the index's name, or that
// the table has no vector column named embedding. Run what Schema renders in a
// migration, or pass WithCreateSchema where there are no migrations to run.
var ErrSchemaMissing = platformerrors.New("pgvector index schema is missing")

// Schema returns the DDL for the index named indexName: the vector extension, the
// table, and an HNSW index over its embeddings with the operator class of
// cfg.Metric. It is for the caller's own migrations, because NewIndexManager runs
// none of it unless given WithCreateSchema:
//
//	schema, err := pgvector.Schema(&pgvector.Config{Dimension: 1536}, "docs")
//	...
//	body, err := schema.SQL(dialect.Postgres, "")
//
// Rendered under a non-empty prefix, the table is ddl.Qualify(prefix) + indexName,
// and that is the name to give NewIndexManager.
//
// The schema has a body for Postgres only, and renders no statements for any other
// dialect. Creating the extension takes a role allowed to.
//
// A migration that has shipped does not change with the config. A new Dimension or
// Metric needs a migration of its own, and NewIndexManager refuses the old table
// until it has run.
func Schema(cfg *Config, indexName string) (ddl.Schema, error) {
	if cfg == nil {
		return ddl.Schema{}, vectorsearch.ErrNilConfig
	}

	resolved := cfg.WithDefaults()

	if resolved.Dimension < 1 {
		return ddl.Schema{}, platformerrors.Wrapf(vectorsearch.ErrInvalidDimension, "dimension %d", resolved.Dimension)
	}
	if !validIdentifier(indexName) {
		return ddl.Schema{}, platformerrors.Wrapf(ErrInvalidIdentifier, "index name %q", indexName)
	}
	if !validIdentifier(resolved.MetadataColumn) {
		return ddl.Schema{}, platformerrors.Wrapf(ErrInvalidIdentifier, "metadata column %q", resolved.MetadataColumn)
	}

	_, opsClass, err := operatorAndOpClass(resolved.Metric)
	if err != nil {
		return ddl.Schema{}, err
	}

	// Quoted, because every statement this package runs quotes the name too, and an
	// unquoted one would be folded to lowercase here and nowhere else.
	table := `"` + ddl.Placeholder + indexName + `"`
	index := `"` + ddl.Placeholder + indexName + `_embedding_idx"`

	return ddl.Schema{
		Component: "pgvector",
		Postgres: fmt.Sprintf(`CREATE EXTENSION IF NOT EXISTS vector;

CREATE TABLE IF NOT EXISTS %s (
	id text PRIMARY KEY,
	embedding vector(%d) NOT NULL,
	%s jsonb NOT NULL DEFAULT '{}'::jsonb
);

CREATE INDEX IF NOT EXISTS %s ON %s USING hnsw (embedding %s);
`,
			table, resolved.Dimension, dialect.Postgres.QuoteIdentifier(resolved.MetadataColumn),
			index, table, opsClass,
		),
	}, nil
}

// ensureSchemaLockKey is the constant int64 used for a Postgres transaction-scoped
// advisory lock around schema creation. Without serialization, concurrent calls to
// CREATE EXTENSION IF NOT EXISTS race against themselves: Postgres' existence check
// is not atomic with the catalog insert, so racing transactions can both pass the
// check and one of them then collides on pg_extension_name_index. The constant value
// is arbitrary but must be stable across processes that share a database.
const ensureSchemaLockKey int64 = 0x7067766563746f72 // "pgvector" as ASCII

// createSchema runs the statements Schema renders. It is safe to call repeatedly and
// concurrently — concurrent callers serialize via a transaction-scoped advisory lock
// so they observe each other's CREATE EXTENSION as already-done.
func (i *IndexManager[T]) createSchema(ctx context.Context, schema ddl.Schema) error {
	ctx, op := i.o11y.Begin(ctx)
	defer op.End()

	stmts, err := schema.Statements(dialect.Postgres, "")
	if err != nil {
		i.errCounter.Add(ctx, 1)
		return op.Error(err, "rendering pgvector schema")
	}

	// The advisory lock is transaction-scoped, so concurrent callers serialize until this
	// transaction commits or rolls back — both released for us by WithTransaction.
	if err = i.db.WithTransaction(ctx, func(tx database.Tx) error {
		if _, execErr := tx.ExecContext(ctx, `SELECT pg_advisory_xact_lock($1)`, ensureSchemaLockKey); execErr != nil {
			return op.Error(execErr, "acquiring pgvector schema advisory lock")
		}

		for _, stmt := range stmts {
			if _, execErr := tx.ExecContext(ctx, stmt); execErr != nil {
				return op.Error(execErr, "creating pgvector schema (%s)", firstWords(stmt))
			}
		}

		return nil
	}); err != nil {
		i.errCounter.Add(ctx, 1)
		return err
	}

	return nil
}

const (
	// tableShapeQuery reads whether the table exists and the declared dimension of
	// its embedding column, which is NULL without a vector column by that name. The
	// name goes through to_regclass so that it resolves the way it will in the
	// statements this package runs, search_path included.
	tableShapeQuery = `SELECT to_regclass($1::text) IS NOT NULL, (
	SELECT a.atttypmod
	FROM pg_attribute a
	JOIN pg_type t ON t.oid = a.atttypid
	WHERE a.attrelid = to_regclass($1::text) AND a.attname = 'embedding' AND NOT a.attisdropped AND t.typname = 'vector'
)`

	// operatorClassQuery reads the operator class of every usable index over the
	// embedding column. It reads the catalog rather than looking for the index by
	// name, because the name is the migration's to choose. pgvector also defines a
	// btree operator class, which orders vectors but ranks none.
	operatorClassQuery = `SELECT DISTINCT opc.opcname::text
FROM pg_index ix
JOIN pg_class ic ON ic.oid = ix.indexrelid
JOIN pg_am am ON am.oid = ic.relam
JOIN pg_opclass opc ON opc.oid = ix.indclass[0]
JOIN pg_attribute a ON a.attrelid = ix.indrelid AND a.attnum = ix.indkey[0]
WHERE ix.indrelid = to_regclass($1::text) AND ix.indisvalid AND a.attname = 'embedding' AND am.amname <> 'btree'
ORDER BY 1`
)

// verifySchema checks that the table exists and was built for this index's dimension
// and metric.
func (i *IndexManager[T]) verifySchema(ctx context.Context) error {
	ctx, op := i.o11y.Begin(ctx)
	defer op.End()

	if err := i.checkSchema(ctx, op); err != nil {
		i.errCounter.Add(ctx, 1)
		return op.Error(err, "verifying pgvector schema")
	}

	return nil
}

func (i *IndexManager[T]) checkSchema(ctx context.Context, op observability.Operation) error {
	// The writer, because a replica may not have replayed the migration yet.
	db := i.db.Writer()

	var (
		exists    bool
		dimension sql.NullInt64
	)
	if err := db.QueryRowContext(ctx, tableShapeQuery, i.quotedIndex).Scan(&exists, &dimension); err != nil {
		return platformerrors.Wrap(err, "reading table shape")
	}

	switch {
	case !exists:
		return platformerrors.Wrapf(ErrSchemaMissing, "table %s does not exist", i.quotedIndex)
	case !dimension.Valid:
		return platformerrors.Wrapf(ErrSchemaMissing, "table %s has no vector column named embedding", i.quotedIndex)
	case dimension.Int64 < 1:
		return platformerrors.Wrapf(vectorsearch.ErrIndexMismatch,
			"table %s has embeddings of no fixed dimension, config has dimension %d", i.quotedIndex, i.dimension)
	case dimension.Int64 != int64(i.dimension):
		return platformerrors.Wrapf(vectorsearch.ErrIndexMismatch,
			"table %s has dimension %d, config has dimension %d", i.quotedIndex, dimension.Int64, i.dimension)
	}

	classes, err := database.ScanStrings(ctx, db, "pgvector operator class", operatorClassQuery, []any{i.quotedIndex})
	if err != nil {
		return platformerrors.Wrap(err, "reading index operator classes")
	}

	if len(classes) == 0 {
		// Not a mismatch: with no index to disagree with, a query scans the table and
		// ranks by the operator it names.
		op.Logger().Info("pgvector table has no index on its embeddings, so every query scans it")
		return nil
	}

	if !slices.Contains(classes, i.indexOpsClass) {
		return platformerrors.Wrapf(vectorsearch.ErrIndexMismatch,
			"table %s is indexed with operator class %s, config's metric needs %s", i.quotedIndex, strings.Join(classes, ", "), i.indexOpsClass)
	}

	return nil
}
