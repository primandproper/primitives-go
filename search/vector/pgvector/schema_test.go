package pgvector

import (
	"fmt"
	"strings"
	"testing"

	cbnoop "github.com/primandproper/primitives-go/v3/circuitbreaking/noop"
	"github.com/primandproper/primitives-go/v3/database"
	"github.com/primandproper/primitives-go/v3/database/ddl"
	"github.com/primandproper/primitives-go/v3/database/dialect"
	"github.com/primandproper/primitives-go/v3/identifiers"
	vectorsearch "github.com/primandproper/primitives-go/v3/search/vector"

	"github.com/shoenig/test"
	"github.com/shoenig/test/must"
)

func TestSchema(T *testing.T) {
	T.Parallel()

	T.Run("renders the extension, the table and the index", func(t *testing.T) {
		t.Parallel()

		schema, err := Schema(&Config{Dimension: 3, Metric: vectorsearch.DistanceEuclidean, MetadataColumn: "payload"}, "Docs")
		must.NoError(t, err)

		stmts, err := schema.Statements(dialect.Postgres, "app")
		must.NoError(t, err)
		must.SliceLen(t, 3, stmts)
		test.EqOp(t, `CREATE EXTENSION IF NOT EXISTS vector`, stmts[0])
		test.StrHasPrefix(t, `CREATE TABLE IF NOT EXISTS "app_Docs" (`, stmts[1])
		test.StrContains(t, stmts[1], "embedding vector(3) NOT NULL")
		test.StrContains(t, stmts[1], `"payload" jsonb`)
		test.EqOp(t, `CREATE INDEX IF NOT EXISTS "app_Docs_embedding_idx" ON "app_Docs" USING hnsw (embedding vector_l2_ops)`, stmts[2])

		test.Eq(t, []string{"app_Docs"}, schema.Tables("app"))
	})

	T.Run("applies the config's defaults without writing to it", func(t *testing.T) {
		t.Parallel()

		cfg := &Config{Dimension: 3}
		schema, err := Schema(cfg, "docs")
		must.NoError(t, err)
		test.StrContains(t, schema.Postgres, "vector_cosine_ops")
		test.StrContains(t, schema.Postgres, `"metadata" jsonb`)
		test.EqOp(t, Config{Dimension: 3}, *cfg)
	})

	T.Run("refuses a name whose index name postgres would truncate", func(t *testing.T) {
		t.Parallel()

		schema, err := Schema(&Config{Dimension: 3}, strings.Repeat("a", 60))
		must.NoError(t, err)

		_, err = schema.Statements(dialect.Postgres, "")
		test.ErrorIs(t, err, ddl.ErrPrefixTooLong)
	})

	for _, tc := range []struct {
		cfg     *Config
		wantErr error
		name    string
		index   string
	}{
		{name: "nil config", index: "docs", wantErr: vectorsearch.ErrNilConfig},
		{name: "no dimension", cfg: &Config{}, index: "docs", wantErr: vectorsearch.ErrInvalidDimension},
		{name: "unknown metric", cfg: &Config{Dimension: 3, Metric: "weird"}, index: "docs", wantErr: vectorsearch.ErrInvalidMetric},
		{name: "bad index name", cfg: &Config{Dimension: 3}, index: `docs"; DROP TABLE users`, wantErr: ErrInvalidIdentifier},
		{name: "bad metadata column", cfg: &Config{Dimension: 3, MetadataColumn: "a-b"}, index: "docs", wantErr: ErrInvalidIdentifier},
	} {
		T.Run(tc.name, func(t *testing.T) {
			t.Parallel()

			_, err := Schema(tc.cfg, tc.index)
			test.ErrorIs(t, err, tc.wantErr)
		})
	}
}

// runSchemaTests runs what needs a real pgvector, against client.
func runSchemaTests(t *testing.T, client database.Client) {
	t.Helper()

	build := func(t *testing.T, cfg *Config, name string, opts ...Option) error {
		t.Helper()

		idx, err := NewIndexManager[doc](t.Context(), cfg, client, name, cbnoop.NewCircuitBreaker(), opts...)
		if err != nil {
			test.Nil(t, idx)
		}

		return err
	}

	exec := func(t *testing.T, stmts ...string) {
		t.Helper()

		for _, stmt := range stmts {
			_, err := client.Writer().ExecContext(t.Context(), stmt)
			must.NoError(t, err)
		}
	}

	// Creates the extension up front, for the tests that write their own tables.
	must.NoError(t, build(t, &Config{Dimension: 3}, "extension_"+identifiers.New(), WithCreateSchema()))

	t.Run("creates nothing by default", func(t *testing.T) {
		t.Parallel()

		name := "absent_" + identifiers.New()
		test.ErrorIs(t, build(t, &Config{Dimension: 3}, name), ErrSchemaMissing)

		var exists bool
		must.NoError(t, client.Writer().QueryRowContext(t.Context(), `SELECT to_regclass($1) IS NOT NULL`, name).Scan(&exists))
		test.False(t, exists)
	})

	t.Run("accepts the table a migration made from Schema", func(t *testing.T) {
		t.Parallel()

		name := "Migrated_" + identifiers.New()
		schema, err := Schema(&Config{Dimension: 3}, name)
		must.NoError(t, err)
		stmts, err := schema.Statements(dialect.Postgres, "app")
		must.NoError(t, err)
		exec(t, stmts...)

		idx, err := NewIndexManager[doc](t.Context(), &Config{Dimension: 3}, client, "app_"+name, cbnoop.NewCircuitBreaker())
		must.NoError(t, err)
		must.NoError(t, idx.Upsert(t.Context(), vectorsearch.Vector[doc]{ID: "a", Embedding: []float32{1, 0, 0}}))
	})

	for _, tc := range []*struct {
		name string
		opts []Option
	}{
		{name: "without WithCreateSchema"},
		{name: "with WithCreateSchema", opts: []Option{WithCreateSchema()}},
	} {
		t.Run("refuses a table of another shape "+tc.name, func(t *testing.T) {
			t.Parallel()

			name := "shape_" + identifiers.New()
			must.NoError(t, build(t, &Config{Dimension: 3}, name, WithCreateSchema()))

			err := build(t, &Config{Dimension: 4}, name, tc.opts...)
			must.ErrorIs(t, err, vectorsearch.ErrIndexMismatch)
			test.StrContains(t, err.Error(), "has dimension 3, config has dimension 4")

			err = build(t, &Config{Dimension: 3, Metric: vectorsearch.DistanceEuclidean}, name, tc.opts...)
			must.ErrorIs(t, err, vectorsearch.ErrIndexMismatch)
			test.StrContains(t, err.Error(), "vector_cosine_ops")
			test.StrContains(t, err.Error(), "vector_l2_ops")
		})
	}

	for _, tc := range []*struct {
		wantErr error
		name    string
		column  string
		index   string
	}{
		{name: "a table with no embedding column", column: "other int", wantErr: ErrSchemaMissing},
		{name: "an embedding that is not a vector", column: "embedding text", wantErr: ErrSchemaMissing},
		{name: "a vector of no fixed dimension", column: "embedding vector", wantErr: vectorsearch.ErrIndexMismatch},
		{name: "a table with no index", column: "embedding vector(3)"},
		{name: "a btree index, which ranks nothing", column: "embedding vector(3)", index: "btree (embedding)"},
		{name: "an ivfflat index of the right class", column: "embedding vector(3)", index: "ivfflat (embedding vector_cosine_ops)"},
		{name: "an ivfflat index of the wrong class", column: "embedding vector(3)", index: "ivfflat (embedding vector_ip_ops)", wantErr: vectorsearch.ErrIndexMismatch},
	} {
		t.Run(tc.name, func(t *testing.T) {
			t.Parallel()

			name := "own_" + identifiers.New()
			exec(t, fmt.Sprintf(`CREATE TABLE %s (id text PRIMARY KEY, %s, metadata jsonb)`, name, tc.column))
			if tc.index != "" {
				exec(t, fmt.Sprintf(`CREATE INDEX ON %s USING %s`, name, tc.index))
			}

			err := build(t, &Config{Dimension: 3}, name)
			if tc.wantErr == nil {
				test.NoError(t, err)
				return
			}
			test.ErrorIs(t, err, tc.wantErr)
		})
	}
}
