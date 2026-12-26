package qdrant

import (
	"context"
	"math"
	"net/http"
	"testing"

	circuitbreakingmock "github.com/primandproper/primitives-go/v3/circuitbreaking/mock"
	vectorsearch "github.com/primandproper/primitives-go/v3/search/vector"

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

	for _, tc := range []struct {
		call     func(context.Context, *IndexManager[doc]) error
		name     string
		stub     qdrantStub
		failures int
		cancel   bool
	}{
		{name: "upsert with an invalid ID", call: upsert(vectorsearch.Vector[doc]{ID: "a"})},
		{name: "upsert without an embedding", call: upsert(vectorsearch.Vector[doc]{ID: "1"})},
		{name: "upsert of the wrong dimension", call: upsert(vectorsearch.Vector[doc]{ID: "1", Embedding: []float32{1}})},
		{name: "delete with an invalid ID", call: func(ctx context.Context, im *IndexManager[doc]) error { return im.Delete(ctx, "a") }},
		{name: "upsert that will not encode", call: upsert(vectorsearch.Vector[doc]{ID: "1", Embedding: []float32{float32(math.NaN()), 0, 0}})},
		{name: "query with a filter that will not encode", call: func(ctx context.Context, im *IndexManager[doc]) error {
			_, err := im.Query(ctx, vectorsearch.QueryRequest{Embedding: []float32{1, 0, 0}, Filter: make(chan int)})
			return err
		}},
		{name: "query answered with invalid JSON", call: query, stub: qdrantStub{pointsSearchBody: "{"}},
		{name: "query answered with an invalid ID", call: query, stub: qdrantStub{pointsSearchBody: `{"result":[{"id":[]}]}`}},
		{name: "query answered with an undecodable payload", call: query, stub: qdrantStub{pointsSearchBody: `{"result":[{"id":1,"payload":7}]}`}},
		{name: "query canceled by the caller", call: query, cancel: true},
		{name: "query answered with a 500", call: query, stub: qdrantStub{pointsSearchStatus: http.StatusInternalServerError}, failures: 1},
	} {
		T.Run(tc.name, func(t *testing.T) {
			t.Parallel()

			cb := &circuitbreakingmock.CircuitBreakerMock{
				CannotProceedFunc: func() bool { return false },
				SucceededFunc:     func() {},
				FailedFunc:        func() {},
			}
			im := buildStubIndex(t, &tc.stub, cb)

			ctx, cancel := context.WithCancel(t.Context())
			t.Cleanup(cancel)
			if tc.cancel {
				cancel()
			}

			must.Error(t, tc.call(ctx, im))
			test.SliceLen(t, 1, cb.CannotProceedCalls())
			test.SliceLen(t, tc.failures, cb.FailedCalls())
			test.SliceLen(t, 1-tc.failures, cb.SucceededCalls())
		})
	}
}
