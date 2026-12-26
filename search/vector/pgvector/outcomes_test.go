package pgvector

import (
	"context"
	"testing"

	circuitbreakingmock "github.com/primandproper/primitives-go/v3/circuitbreaking/mock"
	platformerrors "github.com/primandproper/primitives-go/v3/errors"
	vectorsearch "github.com/primandproper/primitives-go/v3/search/vector"

	"github.com/DATA-DOG/go-sqlmock"
	"github.com/shoenig/test"
	"github.com/shoenig/test/must"
)

func TestIndexManager_ReportsOneOutcomePerCall(T *testing.T) {
	T.Parallel()

	query := func(ctx context.Context, im *IndexManager[doc]) error {
		_, err := im.Query(ctx, vectorsearch.QueryRequest{Embedding: []float32{1, 0, 0}})
		return err
	}
	upsert := func(v vectorsearch.Vector[doc]) func(context.Context, *IndexManager[doc]) error {
		return func(ctx context.Context, im *IndexManager[doc]) error { return im.Upsert(ctx, v) }
	}
	columns := []string{"id", "metadata", "distance"}

	for _, tc := range []struct {
		expect   func(sqlmock.Sqlmock)
		call     func(context.Context, *IndexManager[doc]) error
		wantErr  error
		name     string
		failures int
	}{
		{name: "upsert without an ID", call: upsert(vectorsearch.Vector[doc]{}), wantErr: platformerrors.ErrInvalidIDProvided},
		{name: "upsert without an embedding", call: upsert(vectorsearch.Vector[doc]{ID: "a"}), wantErr: vectorsearch.ErrEmptyEmbedding},
		{name: "upsert of the wrong dimension", call: upsert(vectorsearch.Vector[doc]{ID: "a", Embedding: []float32{1}}), wantErr: vectorsearch.ErrDimensionMismatch},
		{name: "query with a filter of the wrong type", wantErr: ErrInvalidFilter, call: func(ctx context.Context, im *IndexManager[doc]) error {
			_, err := im.Query(ctx, vectorsearch.QueryRequest{Embedding: []float32{1, 0, 0}, Filter: 1})
			return err
		}},
		{name: "query answered with undecodable metadata", call: query, expect: func(m sqlmock.Sqlmock) {
			m.ExpectQuery("SELECT").WillReturnRows(sqlmock.NewRows(columns).AddRow("a", []byte("{"), 0.5))
		}},
		{name: "query answered with a row that will not scan", call: query, expect: func(m sqlmock.Sqlmock) {
			m.ExpectQuery("SELECT").WillReturnRows(sqlmock.NewRows(columns).AddRow("a", []byte("{}"), "far"))
		}},
		{name: "query canceled by the caller", call: query, wantErr: context.Canceled, expect: func(m sqlmock.Sqlmock) {
			m.ExpectQuery("SELECT").WillReturnError(context.Canceled)
		}},
		{name: "query that timed out", call: query, wantErr: context.DeadlineExceeded, failures: 1, expect: func(m sqlmock.Sqlmock) {
			m.ExpectQuery("SELECT").WillReturnError(context.DeadlineExceeded)
		}},
	} {
		T.Run(tc.name, func(t *testing.T) {
			t.Parallel()

			db, mock, err := sqlmock.New()
			must.NoError(t, err)
			t.Cleanup(func() { _ = db.Close() })
			if tc.expect != nil {
				tc.expect(mock)
			}

			cb := &circuitbreakingmock.CircuitBreakerMock{
				CannotProceedFunc: func() bool { return false },
				SucceededFunc:     func() {},
				FailedFunc:        func() {},
			}
			im, _ := newRecordingIndex(t)
			im.circuitBreaker = cb
			im.db = &testDBClient{db: db}

			err = tc.call(t.Context(), im)
			must.Error(t, err)
			if tc.wantErr != nil {
				test.ErrorIs(t, err, tc.wantErr)
			}

			test.SliceLen(t, 1, cb.CannotProceedCalls())
			test.SliceLen(t, tc.failures, cb.FailedCalls())
			test.SliceLen(t, 1-tc.failures, cb.SucceededCalls())
		})
	}
}
