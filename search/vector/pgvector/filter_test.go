package pgvector

import (
	"slices"
	"testing"

	cbnoop "github.com/primandproper/primitives-go/v3/circuitbreaking/noop"
	"github.com/primandproper/primitives-go/v3/database"
	"github.com/primandproper/primitives-go/v3/identifiers"
	searchfilter "github.com/primandproper/primitives-go/v3/search/filter"
	"github.com/primandproper/primitives-go/v3/search/internal/filtertest"
	vectorsearch "github.com/primandproper/primitives-go/v3/search/vector"

	"github.com/DATA-DOG/go-sqlmock"
	"github.com/shoenig/test"
	"github.com/shoenig/test/must"
)

func TestIndexManager_queryStatement(T *testing.T) {
	T.Parallel()

	im, _ := newRecordingIndex(T)
	im.quotedIndex, im.quotedMetadataCol, im.distanceOperator = `"docs"`, `"metadata"`, "<=>"
	embedding := []float32{1, 0, 0}

	T.Run("without a filter", func(t *testing.T) {
		t.Parallel()

		stmt, args, err := im.queryStatement(vectorsearch.QueryRequest{Embedding: embedding, TopK: 5})
		must.NoError(t, err)
		test.EqOp(t, `SELECT id, "metadata", embedding <=> $1::vector AS distance FROM "docs" ORDER BY distance ASC LIMIT $2`, stmt)
		test.Eq(t, []any{"[1,0,0]", 5}, args)
	})

	T.Run("binds every field and value", func(t *testing.T) {
		t.Parallel()

		stmt, args, err := im.queryStatement(vectorsearch.QueryRequest{Embedding: embedding, TopK: 5, Filter: searchfilter.And(
			searchfilter.Eq("tenant_id", filtertest.Injection),
			searchfilter.Not(searchfilter.In("kind", `q"`, 2)),
		)})
		must.NoError(t, err)
		test.EqOp(t, `SELECT id, "metadata", embedding <=> $1::vector AS distance FROM "docs"`+
			` WHERE ((("metadata" -> $3::text) @> $4::text::jsonb)`+
			` AND NOT COALESCE((("metadata" -> $5::text) @> ANY($6::text::jsonb[])), false))`+
			` ORDER BY (embedding <=> $1::vector) + 0 ASC LIMIT $2`, stmt)
		test.Eq(t, []any{"[1,0,0]", 5, "tenant_id", `"x' OR '1'='1"`, "kind", `{"\"q\\\"\"","2"}`}, args)
	})
}

func TestIndexManager_Query_RefusesAnInvalidFilter(t *testing.T) {
	t.Parallel()

	// sqlmock fails any statement it was not told to expect.
	db, mock, err := sqlmock.New()
	must.NoError(t, err)
	t.Cleanup(func() { _ = db.Close() })

	im, _ := newRecordingIndex(t)
	im.db = &testDBClient{db: db}

	_, err = im.Query(t.Context(), vectorsearch.QueryRequest{
		Embedding: []float32{1, 0, 0},
		Filter:    searchfilter.Eq("tenant_id' = 'a' OR '1", "a"),
	})
	test.ErrorIs(t, err, searchfilter.ErrInvalidFilter)
	test.NoError(t, mock.ExpectationsWereMet())
}

// runFilterTests runs what needs a real pgvector, against client.
func runFilterTests(t *testing.T, client database.Client) {
	t.Helper()

	t.Run("filters", func(t *testing.T) {
		t.Parallel()

		idx, err := NewIndexManager[filtertest.Document](t.Context(), &Config{Dimension: 3}, client, "filters_"+identifiers.New(), cbnoop.NewCircuitBreaker(), WithCreateSchema())
		must.NoError(t, err)

		for _, document := range filtertest.Documents() {
			must.NoError(t, idx.Upsert(t.Context(), vectorsearch.Vector[filtertest.Document]{ID: document.ID, Embedding: []float32{1, 0, 0}, Metadata: document}))
		}

		for _, tc := range filtertest.Cases() {
			t.Run(tc.Name, func(t *testing.T) {
				results, queryErr := idx.Query(t.Context(), vectorsearch.QueryRequest{Embedding: []float32{1, 0, 0}, TopK: 100, Filter: tc.Filter})
				must.NoError(t, queryErr)

				var got []string
				for _, result := range results {
					got = append(got, result.ID)
				}
				slices.Sort(got)
				test.Eq(t, tc.WantIDs, got)
			})
		}
	})

	t.Run("a filter for few rows still fills the page", func(t *testing.T) {
		t.Parallel()

		idx, err := NewIndexManager[filtertest.Document](t.Context(), &Config{Dimension: 3}, client, "sparse_"+identifiers.New(), cbnoop.NewCircuitBreaker(), WithCreateSchema())
		must.NoError(t, err)

		// Every one of tenant b's vectors is nearer the query than any of tenant
		// a's, and there are far more of them than an HNSW scan considers.
		_, err = client.Writer().ExecContext(t.Context(), `INSERT INTO `+idx.quotedIndex+` (id, embedding, metadata)
			SELECT 'b' || n, format('[1,%s,%s]', (sin(n) + 1) / 20, (cos(n * 7) + 1) / 20)::vector, '{"tenant_id":"b"}'::jsonb FROM generate_series(1, 2000) n`)
		must.NoError(t, err)
		_, err = client.Writer().ExecContext(t.Context(), `INSERT INTO `+idx.quotedIndex+` (id, embedding, metadata)
			SELECT 'a' || n, format('[0,1,%s]', n)::vector, '{"tenant_id":"a"}'::jsonb FROM generate_series(0, 7) n`)
		must.NoError(t, err)

		stmt, args, err := idx.queryStatement(vectorsearch.QueryRequest{Embedding: []float32{1, 0.05, 0}, TopK: 5, Filter: searchfilter.Eq("tenant_id", "a")})
		must.NoError(t, err)

		// A table this small is one the planner would scan anyway, so it is told to
		// prefer the index, as it would on its own over a large one. Turning off
		// iterative scans, which older versions of pgvector do not have, stands in
		// for a table larger than they will visit.
		var got []string
		must.NoError(t, client.WithTransaction(t.Context(), func(tx database.Tx) error {
			for _, setting := range []string{"enable_seqscan", "enable_sort", "hnsw.iterative_scan"} {
				if _, execErr := tx.ExecContext(t.Context(), "SET LOCAL "+setting+" = off"); execErr != nil {
					return execErr
				}
			}

			rows, queryErr := tx.QueryContext(t.Context(), stmt, args...)
			if queryErr != nil {
				return queryErr
			}
			defer func() { _ = rows.Close() }()

			for rows.Next() {
				var (
					id       string
					metadata []byte
					distance float64
				)
				if scanErr := rows.Scan(&id, &metadata, &distance); scanErr != nil {
					return scanErr
				}
				got = append(got, id)
			}
			return rows.Err()
		}))
		test.Eq(t, []string{"a0", "a1", "a2", "a3", "a4"}, got)
	})

	t.Run("a filter can use an index on its field", func(t *testing.T) {
		t.Parallel()

		idx, err := NewIndexManager[filtertest.Document](t.Context(), &Config{Dimension: 3}, client, "gin_"+identifiers.New(), cbnoop.NewCircuitBreaker(), WithCreateSchema())
		must.NoError(t, err)
		_, err = client.Writer().ExecContext(t.Context(), `CREATE INDEX field_idx ON `+idx.quotedIndex+` USING gin ((metadata -> 'tenant_id'))`)
		must.NoError(t, err)

		stmt, args, err := idx.queryStatement(vectorsearch.QueryRequest{Embedding: []float32{1, 0, 0}, TopK: 5, Filter: searchfilter.And(
			searchfilter.Eq("tenant_id", "a"), searchfilter.Not(searchfilter.Eq("owner", "b")),
		)})
		must.NoError(t, err)

		var plan []byte
		must.NoError(t, client.WithTransaction(t.Context(), func(tx database.Tx) error {
			if _, execErr := tx.ExecContext(t.Context(), "SET LOCAL enable_seqscan = off"); execErr != nil {
				return execErr
			}
			return tx.QueryRowContext(t.Context(), "EXPLAIN (FORMAT JSON) "+stmt, args...).Scan(&plan)
		}))
		test.StrContains(t, string(plan), "field_idx")
	})
}
