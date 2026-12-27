package qdrant

import (
	"context"
	"encoding/json"
	"fmt"
	"math"
	"net"
	"net/http"
	"net/http/httptest"
	"strings"
	"testing"
	"time"

	"github.com/primandproper/primitives-go/v3/circuitbreaking"
	circuitbreakingmock "github.com/primandproper/primitives-go/v3/circuitbreaking/mock"
	cbnoop "github.com/primandproper/primitives-go/v3/circuitbreaking/noop"
	"github.com/primandproper/primitives-go/v3/config"
	platformerrors "github.com/primandproper/primitives-go/v3/errors"
	"github.com/primandproper/primitives-go/v3/identifiers"
	"github.com/primandproper/primitives-go/v3/observability"
	"github.com/primandproper/primitives-go/v3/observability/keys"
	searchfilter "github.com/primandproper/primitives-go/v3/search/filter"
	vectorsearch "github.com/primandproper/primitives-go/v3/search/vector"
	"github.com/primandproper/primitives-go/v3/testutils/containers"

	"github.com/shoenig/test"
	"github.com/shoenig/test/must"
	"github.com/testcontainers/testcontainers-go"
	"github.com/testcontainers/testcontainers-go/wait"
)

const qdrantImage = "qdrant/qdrant:v1.13.0"

type doc struct {
	Kind  string `json:"kind"`
	Title string `json:"title"`
}

// collectionBody is the part of qdrant's description of a collection that this package
// reads, for the one buildStubIndex and its neighbors configure.
const collectionBody = `{"result":{"config":{"params":{"vectors":{"size":3,"distance":"Cosine"}}}}}`

// qdrantStub is a configurable httptest handler for qdrant REST endpoints.
type qdrantStub struct {
	pointsSearchBody    string
	collectionGetBody   string
	collectionGetStatus int
	collectionPutStatus int
	pointsPutStatus     int
	pointsDeleteStatus  int
	pointsSearchStatus  int
}

func (s *qdrantStub) ServeHTTP(w http.ResponseWriter, r *http.Request) {
	okBody := `{"result":true,"status":"ok","time":0}`
	path := r.URL.Path

	switch {
	case r.Method == http.MethodGet && strings.Contains(path, "/collections/"):
		status := s.collectionGetStatus
		if status == 0 {
			status = http.StatusOK
		}
		w.WriteHeader(status)
		if status == http.StatusOK {
			body := s.collectionGetBody
			if body == "" {
				body = collectionBody
			}
			_, _ = w.Write([]byte(body))
		}

	case r.Method == http.MethodPut && strings.Contains(path, "/points"):
		status := s.pointsPutStatus
		if status == 0 {
			status = http.StatusOK
		}
		w.WriteHeader(status)
		if status == http.StatusOK {
			_, _ = w.Write([]byte(okBody))
		}

	case r.Method == http.MethodPut && strings.Contains(path, "/collections/"):
		status := s.collectionPutStatus
		if status == 0 {
			status = http.StatusOK
		}
		w.WriteHeader(status)
		if status == http.StatusOK {
			_, _ = w.Write([]byte(okBody))
		}

	case r.Method == http.MethodPost && strings.Contains(path, "/points/delete"):
		status := s.pointsDeleteStatus
		if status == 0 {
			status = http.StatusOK
		}
		w.WriteHeader(status)
		if status == http.StatusOK {
			_, _ = w.Write([]byte(okBody))
		}

	case r.Method == http.MethodPost && strings.Contains(path, "/points/search"):
		status := s.pointsSearchStatus
		if status == 0 {
			status = http.StatusOK
		}
		w.WriteHeader(status)
		body := s.pointsSearchBody
		if body == "" {
			body = `{"result":[]}`
		}
		_, _ = w.Write([]byte(body))

	default:
		http.Error(w, fmt.Sprintf("unexpected %s %s", r.Method, path), http.StatusBadRequest)
	}
}

// buildStubIndex creates an indexManager backed by an httptest server using the given stub.
// The server is closed when the test finishes.
func buildStubIndex(t *testing.T, stub *qdrantStub, cb circuitbreaking.CircuitBreaker) *IndexManager[doc] {
	t.Helper()

	srv := httptest.NewServer(stub)
	t.Cleanup(srv.Close)

	if cb == nil {
		cb = cbnoop.NewCircuitBreaker()
	}

	idx, err := NewIndexManager[doc](
		t.Context(),
		&Config{BaseURL: srv.URL, Dimension: 3, Metric: vectorsearch.DistanceCosine, Timeout: config.Duration(time.Second)},
		"test",
		cb,
	)
	must.NoError(t, err)

	return idx
}

// buildRecordingIndex builds a stub-backed indexManager with a RecordingObserver
// swapped in, so a test can assert which fields an operation observed. The
// returned observer captures the LAST operation Begun, so drive a single method
// per recording index.
func buildRecordingIndex(t *testing.T, stub *qdrantStub, cb circuitbreaking.CircuitBreaker) (*IndexManager[doc], *observability.RecordingObserver) {
	t.Helper()

	idx := buildStubIndex(t, stub, cb)

	// Seeded as NewIndexManager seeds it: the collection is stated once at
	// construction.
	obs := observability.NewRecordingObserverWithValues(map[string]any{keys.IndexNameKey: idx.collection})
	idx.o11y = obs

	return idx, obs
}

// --------- unit tests (no container required) ---------

func TestMetricToDistance(T *testing.T) {
	T.Parallel()

	cases := []struct {
		metric vectorsearch.DistanceMetric
		want   string
	}{
		{vectorsearch.DistanceCosine, "Cosine"},
		{vectorsearch.DistanceDotProduct, "Dot"},
		{vectorsearch.DistanceEuclidean, "Euclid"},
	}
	for _, c := range cases {
		T.Run(string(c.metric), func(t *testing.T) {
			t.Parallel()
			got, err := metricToDistance(c.metric)
			must.NoError(t, err)
			test.EqOp(t, c.want, got)
		})
	}

	T.Run("invalid", func(t *testing.T) {
		t.Parallel()
		_, err := metricToDistance("nonsense")
		must.ErrorIs(t, err, vectorsearch.ErrInvalidMetric)
	})
}

func TestStringifyID(T *testing.T) {
	T.Parallel()

	T.Run("string", func(t *testing.T) {
		t.Parallel()
		s, err := stringifyID("abc")
		must.NoError(t, err)
		test.EqOp(t, "abc", s)
	})

	T.Run("number", func(t *testing.T) {
		t.Parallel()
		s, err := stringifyID(json.Number("9007199254740993"))
		must.NoError(t, err)
		test.EqOp(t, "9007199254740993", s)
	})

	T.Run("a float may already have been rounded", func(t *testing.T) {
		t.Parallel()
		_, err := stringifyID(float64(42))
		must.Error(t, err)
	})

	T.Run("unsupported", func(t *testing.T) {
		t.Parallel()
		_, err := stringifyID(true)
		must.Error(t, err)
	})
}

func TestPointID(T *testing.T) {
	T.Parallel()

	T.Run("unsigned integer becomes a uint64", func(t *testing.T) {
		t.Parallel()
		got, hashed, err := pointID("10000000")
		must.NoError(t, err)
		test.False(t, hashed)
		test.EqOp(t, uint64(10000000), got.(uint64))
	})

	T.Run("uuid is passed through as a string", func(t *testing.T) {
		t.Parallel()
		got, hashed, err := pointID("11111111-1111-1111-1111-111111111111")
		must.NoError(t, err)
		test.False(t, hashed)
		test.EqOp(t, "11111111-1111-1111-1111-111111111111", got.(string))
	})

	T.Run("empty id is rejected", func(t *testing.T) {
		t.Parallel()
		_, _, err := pointID("")
		must.ErrorIs(t, err, platformerrors.ErrInvalidIDProvided)
	})

	T.Run("anything else is hashed, the same way every time", func(t *testing.T) {
		t.Parallel()
		// Pinned, because points already stored are found by it.
		got, hashed, err := pointID("not-a-valid-id")
		must.NoError(t, err)
		test.True(t, hashed)
		test.EqOp(t, "0c88b541-310b-594d-b129-c8a7718e9c9e", got.(string))
	})

	T.Run("the largest unsigned integer is passed through", func(t *testing.T) {
		t.Parallel()
		got, hashed, err := pointID("18446744073709551615")
		must.NoError(t, err)
		test.False(t, hashed)
		test.EqOp(t, uint64(math.MaxUint64), got.(uint64))
	})

	T.Run("a spelling qdrant would not give back is hashed", func(t *testing.T) {
		t.Parallel()
		for _, id := range []string{
			"007",
			"00",
			"6F0B8A5E-3C1D-4E57-9A42-D7B1C05E8F36",
			"6f0b8a5e-3c1d-4e57-9a42-d7b1c05e8F36",
			"6f0b8a5e3c1d4e579a42d7b1c05e8f36",
		} {
			got, hashed, err := pointID(id)
			must.NoError(t, err)
			test.True(t, hashed, test.Sprint(id))
			test.EqOp(t, hashedID(id), got.(string))
		}
	})
}

func TestOriginalID(T *testing.T) {
	T.Parallel()

	roundTrip := func(t *testing.T, id string, metadata *doc) (gotID, rest string) {
		t.Helper()

		payload, err := payloadWithOriginalID(metadata, id)
		must.NoError(t, err)
		encoded, err := json.Marshal(payload)
		must.NoError(t, err)

		gotID, restored, err := restoreOriginalID(hashedID(id), encoded)
		must.NoError(t, err)

		return gotID, string(restored)
	}

	T.Run("round-trips, leaving the metadata as it was", func(t *testing.T) {
		t.Parallel()

		id := identifiers.New()
		got, rest := roundTrip(t, id, &doc{Kind: "k", Title: "t"})
		test.EqOp(t, id, got)
		test.EqJSON(t, `{"kind":"k","title":"t"}`, rest)
	})

	T.Run("without metadata", func(t *testing.T) {
		t.Parallel()

		got, rest := roundTrip(t, "a", nil)
		test.EqOp(t, "a", got)
		test.EqOp(t, "{}", rest)
	})

	T.Run("metadata that encodes to null", func(t *testing.T) {
		t.Parallel()

		var metadata map[string]any
		payload, err := payloadWithOriginalID(&metadata, "a")
		must.NoError(t, err)
		test.MapLen(t, 1, payload.(map[string]json.RawMessage))
	})

	T.Run("metadata that is not an object", func(t *testing.T) {
		t.Parallel()

		_, err := payloadWithOriginalID(new("text"), "a")
		must.Error(t, err)
	})

	T.Run("a field this package did not write is metadata", func(t *testing.T) {
		t.Parallel()

		payload := json.RawMessage(`{"` + originalIDKey + `":"a"}`)
		got, rest, err := restoreOriginalID("42", payload)
		must.NoError(t, err)
		test.EqOp(t, "42", got)
		test.EqOp(t, string(payload), string(rest))
	})
}

func TestScoreToDistance(T *testing.T) {
	T.Parallel()

	T.Run("cosine similarity inverts to a [0,2] distance", func(t *testing.T) {
		t.Parallel()
		// A closer match (higher score) must yield a lower distance.
		test.InDelta(t, 0.05, float64(scoreToDistance("Cosine", 0.95)), 0.0001)
		test.InDelta(t, 0.2, float64(scoreToDistance("Cosine", 0.8)), 0.0001)
		test.True(t, scoreToDistance("Cosine", 0.95) < scoreToDistance("Cosine", 0.8))
	})

	T.Run("dot product negates so higher similarity is lower distance", func(t *testing.T) {
		t.Parallel()
		test.InDelta(t, -0.9, float64(scoreToDistance("Dot", 0.9)), 0.0001)
		test.True(t, scoreToDistance("Dot", 0.9) < scoreToDistance("Dot", 0.1))
	})

	T.Run("euclid is already a distance and is left unchanged", func(t *testing.T) {
		t.Parallel()
		test.InDelta(t, 1.5, float64(scoreToDistance("Euclid", 1.5)), 0.0001)
		test.True(t, scoreToDistance("Euclid", 0.2) < scoreToDistance("Euclid", 1.5))
	})
}

func TestUnmarshalPayload(T *testing.T) {
	T.Parallel()

	T.Run("nil round-trip", func(t *testing.T) {
		t.Parallel()
		out, err := unmarshalPayload[doc](nil)
		must.NoError(t, err)
		test.Nil(t, out)
	})

	T.Run("populated", func(t *testing.T) {
		t.Parallel()
		out, err := unmarshalPayload[doc](json.RawMessage(`{"kind":"doc","title":"hi"}`))
		must.NoError(t, err)
		must.NotNil(t, out)
		test.EqOp(t, "doc", out.Kind)
		test.EqOp(t, "hi", out.Title)
	})

	T.Run("null", func(t *testing.T) {
		t.Parallel()
		out, err := unmarshalPayload[doc](json.RawMessage("null"))
		must.NoError(t, err)
		test.Nil(t, out)
	})

	T.Run("invalid JSON", func(t *testing.T) {
		t.Parallel()
		_, err := unmarshalPayload[doc](json.RawMessage(`{not valid`))
		must.Error(t, err)
	})
}

func TestPayloadFromMetadata(T *testing.T) {
	T.Parallel()

	T.Run("nil metadata", func(t *testing.T) {
		t.Parallel()
		test.Nil(t, payloadFromMetadata[doc](nil))
	})

	T.Run("non-nil metadata", func(t *testing.T) {
		t.Parallel()
		d := &doc{Kind: "k", Title: "t"}
		result := payloadFromMetadata(d)
		must.NotNil(t, result)
		test.Eq[any](t, d, result)
	})
}

func TestWrapStatusError(T *testing.T) {
	T.Parallel()

	T.Run("wraps ErrUnexpectedStatus", func(t *testing.T) {
		t.Parallel()
		err := wrapStatusError(500, []byte("internal error"))
		must.ErrorIs(t, err, ErrUnexpectedStatus)
		test.StrContains(t, err.Error(), "500")
		test.StrContains(t, err.Error(), "internal error")
	})
}

func TestCollectionPath(T *testing.T) {
	T.Parallel()

	T.Run("no suffix", func(t *testing.T) {
		t.Parallel()
		im := &IndexManager[doc]{baseURL: "http://localhost:6333", collection: "my_col"}
		test.EqOp(t, "http://localhost:6333/collections/my_col", im.collectionPath(""))
	})

	T.Run("with suffix", func(t *testing.T) {
		t.Parallel()
		im := &IndexManager[doc]{baseURL: "http://localhost:6333", collection: "my_col"}
		test.EqOp(t, "http://localhost:6333/collections/my_col/points?wait=true", im.collectionPath("/points?wait=true"))
	})

	T.Run("collection name is URL-escaped", func(t *testing.T) {
		t.Parallel()
		im := &IndexManager[doc]{baseURL: "http://localhost:6333", collection: "has space"}
		test.EqOp(t, "http://localhost:6333/collections/has%20space", im.collectionPath(""))
	})
}

func TestNewIndexManager(T *testing.T) {
	T.Parallel()

	T.Run("nil config", func(t *testing.T) {
		t.Parallel()
		_, err := NewIndexManager[doc](t.Context(), nil, "test", cbnoop.NewCircuitBreaker())
		must.ErrorIs(t, err, vectorsearch.ErrNilConfig)
	})

	T.Run("empty collection", func(t *testing.T) {
		t.Parallel()
		_, err := NewIndexManager[doc](t.Context(), &Config{
			BaseURL:   "http://example",
			Dimension: 3,
			Metric:    vectorsearch.DistanceCosine,
		}, "", cbnoop.NewCircuitBreaker())
		must.Error(t, err)
	})

	T.Run("invalid metric", func(t *testing.T) {
		t.Parallel()
		_, err := NewIndexManager[doc](t.Context(), &Config{
			BaseURL:   "http://example",
			Dimension: 3,
			Metric:    "weird",
		}, "test", cbnoop.NewCircuitBreaker())
		must.Error(t, err)
	})

	T.Run("invalid dimension", func(t *testing.T) {
		t.Parallel()
		_, err := NewIndexManager[doc](t.Context(), &Config{
			BaseURL:   "http://example",
			Dimension: 0,
			Metric:    vectorsearch.DistanceCosine,
		}, "test", cbnoop.NewCircuitBreaker())
		must.Error(t, err)
	})

	T.Run("invalid config missing base URL", func(t *testing.T) {
		t.Parallel()
		_, err := NewIndexManager[doc](t.Context(), &Config{
			Dimension: 3,
			Metric:    vectorsearch.DistanceCosine,
		}, "test", cbnoop.NewCircuitBreaker())
		must.Error(t, err)
	})

	T.Run("collection already exists", func(t *testing.T) {
		t.Parallel()
		// GET returns 200 so ensureCollection skips creation
		stub := &qdrantStub{collectionGetStatus: http.StatusOK}
		srv := httptest.NewServer(stub)
		t.Cleanup(srv.Close)

		idx, err := NewIndexManager[doc](
			t.Context(),
			&Config{BaseURL: srv.URL, Dimension: 3, Metric: vectorsearch.DistanceCosine, Timeout: config.Duration(time.Second)},
			"test",
			cbnoop.NewCircuitBreaker(),
		)
		must.NoError(t, err)
		must.NotNil(t, idx)
	})

	for _, tc := range []struct {
		name string
		body string
		want []string
	}{
		{name: "another dimension", body: `{"result":{"config":{"params":{"vectors":{"size":4,"distance":"Cosine"}}}}}`, want: []string{"dimension 4", "dimension 3"}},
		{name: "another distance", body: `{"result":{"config":{"params":{"vectors":{"size":3,"distance":"Dot"}}}}}`, want: []string{"Dot", "Cosine"}},
		{name: "only named vectors", body: `{"result":{"config":{"params":{"vectors":{"image":{"size":3,"distance":"Cosine"}}}}}}`, want: []string{"no unnamed vector"}},
	} {
		T.Run("existing collection has "+tc.name, func(t *testing.T) {
			t.Parallel()
			srv := httptest.NewServer(&qdrantStub{collectionGetBody: tc.body})
			t.Cleanup(srv.Close)

			idx, err := NewIndexManager[doc](t.Context(), &Config{BaseURL: srv.URL, Dimension: 3}, "test", cbnoop.NewCircuitBreaker())
			must.ErrorIs(t, err, vectorsearch.ErrIndexMismatch)
			test.Nil(t, idx)
			for _, want := range tc.want {
				test.StrContains(t, err.Error(), want)
			}
		})
	}

	T.Run("ensureCollection GET is answered with something else", func(t *testing.T) {
		t.Parallel()
		srv := httptest.NewServer(&qdrantStub{collectionGetBody: `<html>`})
		t.Cleanup(srv.Close)

		_, err := NewIndexManager[doc](t.Context(), &Config{BaseURL: srv.URL, Dimension: 3}, "test", cbnoop.NewCircuitBreaker())
		must.Error(t, err)
	})

	T.Run("ensureCollection GET fails with unexpected status", func(t *testing.T) {
		t.Parallel()
		stub := &qdrantStub{collectionGetStatus: http.StatusInternalServerError}
		srv := httptest.NewServer(stub)
		t.Cleanup(srv.Close)

		_, err := NewIndexManager[doc](
			t.Context(),
			&Config{BaseURL: srv.URL, Dimension: 3, Metric: vectorsearch.DistanceCosine, Timeout: config.Duration(time.Second)},
			"test",
			cbnoop.NewCircuitBreaker(),
		)
		must.Error(t, err)
	})

	T.Run("ensureCollection PUT fails", func(t *testing.T) {
		t.Parallel()
		stub := &qdrantStub{
			collectionGetStatus: http.StatusNotFound,
			collectionPutStatus: http.StatusInternalServerError,
		}
		srv := httptest.NewServer(stub)
		t.Cleanup(srv.Close)

		_, err := NewIndexManager[doc](
			t.Context(),
			&Config{BaseURL: srv.URL, Dimension: 3, Metric: vectorsearch.DistanceCosine, Timeout: config.Duration(time.Second)},
			"test",
			cbnoop.NewCircuitBreaker(),
		)
		must.Error(t, err)
	})

	T.Run("ensureCollection unreachable server", func(t *testing.T) {
		t.Parallel()
		_, err := NewIndexManager[doc](
			t.Context(),
			&Config{BaseURL: "http://127.0.0.1:1", Dimension: 3, Metric: vectorsearch.DistanceCosine, Timeout: config.Duration(100 * time.Millisecond)},
			"test",
			cbnoop.NewCircuitBreaker(),
		)
		must.Error(t, err)
	})

	T.Run("default timeout when zero", func(t *testing.T) {
		t.Parallel()
		stub := &qdrantStub{collectionGetStatus: http.StatusOK}
		srv := httptest.NewServer(stub)
		t.Cleanup(srv.Close)

		cfg := &Config{BaseURL: srv.URL, Dimension: 3, Timeout: 0}
		before := *cfg

		idx, err := NewIndexManager[doc](
			t.Context(),
			cfg,
			"test",
			cbnoop.NewCircuitBreaker(),
		)
		must.NoError(t, err)
		must.NotNil(t, idx)
		test.EqOp(t, DefaultTimeout, idx.httpClient.Timeout)

		// The defaults went into the index, not back into the caller's config.
		test.EqOp(t, before, *cfg)
	})

	T.Run("negative timeout is refused", func(t *testing.T) {
		t.Parallel()
		_, err := NewIndexManager[doc](t.Context(), &Config{
			BaseURL:   "http://example",
			Dimension: 3,
			Timeout:   config.Duration(-time.Second),
		}, "test", cbnoop.NewCircuitBreaker())
		must.Error(t, err)
	})

	T.Run("sets api key header", func(t *testing.T) {
		t.Parallel()
		var gotAPIKey string
		srv := httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
			gotAPIKey = r.Header.Get("api-key")
			w.WriteHeader(http.StatusOK)
			_, _ = w.Write([]byte(collectionBody))
		}))
		t.Cleanup(srv.Close)

		_, err := NewIndexManager[doc](
			t.Context(),
			&Config{BaseURL: srv.URL, Dimension: 3, Metric: vectorsearch.DistanceCosine, APIKey: "secret", Timeout: config.Duration(time.Second)},
			"test",
			cbnoop.NewCircuitBreaker(),
		)
		must.NoError(t, err)
		test.EqOp(t, "secret", gotAPIKey)
	})
}

// httptest-based test verifies the request shape we send to qdrant without needing a real qdrant.
func TestNewIndexManager_StubsCollectionCreation(T *testing.T) {
	T.Parallel()

	var (
		gotMethod string
		gotPath   string
		gotBody   map[string]any
	)

	srv := httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		switch {
		case r.Method == http.MethodGet && strings.HasSuffix(r.URL.Path, "/collections/stub"):
			w.WriteHeader(http.StatusNotFound)
		case r.Method == http.MethodPut && strings.HasSuffix(r.URL.Path, "/collections/stub"):
			gotMethod = r.Method
			gotPath = r.URL.Path
			_ = json.NewDecoder(r.Body).Decode(&gotBody)
			w.WriteHeader(http.StatusOK)
			_, _ = w.Write([]byte(`{"result":true,"status":"ok","time":0}`))
		default:
			http.Error(w, "unexpected", http.StatusBadRequest)
		}
	}))
	defer srv.Close()

	idx, err := NewIndexManager[doc](
		T.Context(),
		&Config{BaseURL: srv.URL, Dimension: 3, Metric: vectorsearch.DistanceCosine, Timeout: config.Duration(time.Second)},
		"stub",
		cbnoop.NewCircuitBreaker(),
	)
	must.NoError(T, err)
	must.NotNil(T, idx)

	test.EqOp(T, http.MethodPut, gotMethod)
	test.True(T, strings.HasSuffix(gotPath, "/collections/stub"))
	must.NotNil(T, gotBody)
	vectors, ok := gotBody["vectors"].(map[string]any)
	must.True(T, ok)
	test.Eq[any](T, float64(3), vectors["size"])
	test.Eq[any](T, "Cosine", vectors["distance"])
}

func TestUpsert(T *testing.T) {
	T.Parallel()

	T.Run("empty vectors is a no-op", func(t *testing.T) {
		t.Parallel()
		idx := buildStubIndex(t, &qdrantStub{}, nil)
		must.NoError(t, idx.Upsert(t.Context()))
	})

	T.Run("circuit breaker broken", func(t *testing.T) {
		t.Parallel()
		cb := &circuitbreakingmock.CircuitBreakerMock{
			CannotProceedFunc: func() bool { return true },
		}

		idx := buildStubIndex(t, &qdrantStub{}, cb)

		err := idx.Upsert(t.Context(), vectorsearch.Vector[doc]{ID: "a", Embedding: []float32{1, 0, 0}})
		must.ErrorIs(t, err, circuitbreaking.ErrCircuitBroken)

		must.SliceLen(t, 1, cb.CannotProceedCalls())
	})

	T.Run("rejects empty ID", func(t *testing.T) {
		t.Parallel()
		idx := buildStubIndex(t, &qdrantStub{}, nil)
		err := idx.Upsert(t.Context(), vectorsearch.Vector[doc]{ID: "", Embedding: []float32{1, 0, 0}})
		must.ErrorIs(t, err, platformerrors.ErrInvalidIDProvided)
	})

	T.Run("rejects empty embedding", func(t *testing.T) {
		t.Parallel()
		idx := buildStubIndex(t, &qdrantStub{}, nil)
		err := idx.Upsert(t.Context(), vectorsearch.Vector[doc]{ID: "1", Embedding: nil})
		must.ErrorIs(t, err, vectorsearch.ErrEmptyEmbedding)
	})

	T.Run("rejects wrong dimension", func(t *testing.T) {
		t.Parallel()
		idx := buildStubIndex(t, &qdrantStub{}, nil)
		err := idx.Upsert(t.Context(), vectorsearch.Vector[doc]{ID: "1", Embedding: []float32{1, 0}})
		must.ErrorIs(t, err, vectorsearch.ErrDimensionMismatch)
	})

	T.Run("successful upsert", func(t *testing.T) {
		t.Parallel()
		idx, obs := buildRecordingIndex(t, &qdrantStub{}, nil)
		err := idx.Upsert(t.Context(),
			vectorsearch.Vector[doc]{ID: "1", Embedding: []float32{1, 0, 0}, Metadata: &doc{Kind: "doc", Title: "alpha"}},
			vectorsearch.Vector[doc]{ID: "11111111-1111-1111-1111-111111111111", Embedding: []float32{0, 1, 0}},
		)
		must.NoError(t, err)

		obs.ObservedOperationWithData(t, map[string]any{
			keys.IndexNameKey: idx.collection,
		})
	})

	T.Run("server returns error status", func(t *testing.T) {
		t.Parallel()
		idx, obs := buildRecordingIndex(t, &qdrantStub{pointsPutStatus: http.StatusInternalServerError}, nil)
		err := idx.Upsert(t.Context(), vectorsearch.Vector[doc]{ID: "1", Embedding: []float32{1, 0, 0}})
		must.Error(t, err)
		must.ErrorIs(t, err, ErrUnexpectedStatus)

		// Even on failure the index name must still have been observed, and the
		// failure recorded on the operation.
		op := obs.ObservedOperationWithData(t, map[string]any{
			keys.IndexNameKey: idx.collection,
		})
		must.SliceLen(t, 1, op.Errors)
	})

	T.Run("unreachable server", func(t *testing.T) {
		t.Parallel()
		stub := &qdrantStub{}
		srv := httptest.NewServer(stub)
		idx, err := NewIndexManager[doc](
			t.Context(),
			&Config{BaseURL: srv.URL, Dimension: 3, Metric: vectorsearch.DistanceCosine, Timeout: config.Duration(time.Second)},
			"test",
			cbnoop.NewCircuitBreaker(),
		)
		must.NoError(t, err)
		// Close the server to simulate unreachable
		srv.Close()

		err = idx.Upsert(t.Context(), vectorsearch.Vector[doc]{ID: "1", Embedding: []float32{1, 0, 0}})
		must.Error(t, err)
	})
}

func TestDelete(T *testing.T) {
	T.Parallel()

	T.Run("empty ids is a no-op", func(t *testing.T) {
		t.Parallel()
		idx := buildStubIndex(t, &qdrantStub{}, nil)
		must.NoError(t, idx.Delete(t.Context()))
	})

	T.Run("circuit breaker broken", func(t *testing.T) {
		t.Parallel()
		cb := &circuitbreakingmock.CircuitBreakerMock{
			CannotProceedFunc: func() bool { return true },
		}

		idx := buildStubIndex(t, &qdrantStub{}, cb)

		err := idx.Delete(t.Context(), "some-id")
		must.ErrorIs(t, err, circuitbreaking.ErrCircuitBroken)

		must.SliceLen(t, 1, cb.CannotProceedCalls())
	})

	T.Run("successful delete", func(t *testing.T) {
		t.Parallel()
		idx := buildStubIndex(t, &qdrantStub{}, nil)
		must.NoError(t, idx.Delete(t.Context(), "1", "11111111-1111-1111-1111-111111111111"))
	})

	T.Run("rejects empty ID", func(t *testing.T) {
		t.Parallel()
		idx := buildStubIndex(t, &qdrantStub{}, nil)
		err := idx.Delete(t.Context(), "")
		must.ErrorIs(t, err, platformerrors.ErrInvalidIDProvided)
	})

	T.Run("server returns error status", func(t *testing.T) {
		t.Parallel()
		idx := buildStubIndex(t, &qdrantStub{pointsDeleteStatus: http.StatusInternalServerError}, nil)
		err := idx.Delete(t.Context(), "1")
		must.Error(t, err)
		must.ErrorIs(t, err, ErrUnexpectedStatus)
	})

	T.Run("unreachable server", func(t *testing.T) {
		t.Parallel()
		stub := &qdrantStub{}
		srv := httptest.NewServer(stub)
		idx, err := NewIndexManager[doc](
			t.Context(),
			&Config{BaseURL: srv.URL, Dimension: 3, Metric: vectorsearch.DistanceCosine, Timeout: config.Duration(time.Second)},
			"test",
			cbnoop.NewCircuitBreaker(),
		)
		must.NoError(t, err)
		srv.Close()

		err = idx.Delete(t.Context(), "1")
		must.Error(t, err)
	})
}

func TestWipe(T *testing.T) {
	T.Parallel()

	T.Run("circuit breaker broken", func(t *testing.T) {
		t.Parallel()
		cb := &circuitbreakingmock.CircuitBreakerMock{
			CannotProceedFunc: func() bool { return true },
		}

		idx := buildStubIndex(t, &qdrantStub{}, cb)

		err := idx.Wipe(t.Context())
		must.ErrorIs(t, err, circuitbreaking.ErrCircuitBroken)

		must.SliceLen(t, 1, cb.CannotProceedCalls())
	})

	T.Run("successful wipe", func(t *testing.T) {
		t.Parallel()
		idx := buildStubIndex(t, &qdrantStub{}, nil)
		must.NoError(t, idx.Wipe(t.Context()))
	})

	T.Run("server returns error status", func(t *testing.T) {
		t.Parallel()
		idx := buildStubIndex(t, &qdrantStub{pointsDeleteStatus: http.StatusForbidden}, nil)
		err := idx.Wipe(t.Context())
		must.ErrorIs(t, err, ErrUnexpectedStatus)
	})

	T.Run("unreachable server", func(t *testing.T) {
		t.Parallel()
		stub := &qdrantStub{}
		srv := httptest.NewServer(stub)
		idx, err := NewIndexManager[doc](
			t.Context(),
			&Config{BaseURL: srv.URL, Dimension: 3, Metric: vectorsearch.DistanceCosine, Timeout: config.Duration(time.Second)},
			"test",
			cbnoop.NewCircuitBreaker(),
		)
		must.NoError(t, err)
		srv.Close()

		err = idx.Wipe(t.Context())
		must.Error(t, err)
	})
}

func TestQuery(T *testing.T) {
	T.Parallel()

	T.Run("rejects empty embedding", func(t *testing.T) {
		t.Parallel()
		idx := buildStubIndex(t, &qdrantStub{}, nil)
		_, err := idx.Query(t.Context(), vectorsearch.QueryRequest{Embedding: nil, TopK: 5})
		must.ErrorIs(t, err, vectorsearch.ErrEmptyEmbedding)
	})

	T.Run("rejects wrong dimension", func(t *testing.T) {
		t.Parallel()
		idx := buildStubIndex(t, &qdrantStub{}, nil)
		_, err := idx.Query(t.Context(), vectorsearch.QueryRequest{Embedding: []float32{1, 0}, TopK: 5})
		must.ErrorIs(t, err, vectorsearch.ErrDimensionMismatch)
	})

	T.Run("circuit breaker broken", func(t *testing.T) {
		t.Parallel()
		cb := &circuitbreakingmock.CircuitBreakerMock{
			CannotProceedFunc: func() bool { return true },
		}

		idx := buildStubIndex(t, &qdrantStub{}, cb)

		_, err := idx.Query(t.Context(), vectorsearch.QueryRequest{Embedding: []float32{1, 0, 0}, TopK: 5})
		must.ErrorIs(t, err, circuitbreaking.ErrCircuitBroken)

		must.SliceLen(t, 1, cb.CannotProceedCalls())
	})

	T.Run("defaults TopK to 10", func(t *testing.T) {
		t.Parallel()
		var gotBody map[string]any
		srv := httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
			if r.Method == http.MethodPost && strings.Contains(r.URL.Path, "/points/search") {
				_ = json.NewDecoder(r.Body).Decode(&gotBody)
				w.WriteHeader(http.StatusOK)
				_, _ = w.Write([]byte(`{"result":[]}`))
				return
			}
			// ensureCollection
			w.WriteHeader(http.StatusOK)
			_, _ = w.Write([]byte(collectionBody))
		}))
		t.Cleanup(srv.Close)

		idx, err := NewIndexManager[doc](
			t.Context(),
			&Config{BaseURL: srv.URL, Dimension: 3, Metric: vectorsearch.DistanceCosine, Timeout: config.Duration(time.Second)},
			"test",
			cbnoop.NewCircuitBreaker(),
		)
		must.NoError(t, err)

		_, err = idx.Query(t.Context(), vectorsearch.QueryRequest{Embedding: []float32{1, 0, 0}, TopK: 0})
		must.NoError(t, err)
		must.NotNil(t, gotBody)
		test.Eq[any](t, float64(10), gotBody["limit"])
	})

	T.Run("successful query returns results", func(t *testing.T) {
		t.Parallel()
		searchResp := `{"result":[{"id":"abc","score":0.95,"payload":{"kind":"doc","title":"hello"}},{"id":"def","score":0.8,"payload":null}]}`
		idx, obs := buildRecordingIndex(t, &qdrantStub{pointsSearchBody: searchResp}, nil)

		results, err := idx.Query(t.Context(), vectorsearch.QueryRequest{Embedding: []float32{1, 0, 0}, TopK: 5})
		must.NoError(t, err)
		must.SliceLen(t, 2, results)

		obs.ObservedOperationWithData(t, map[string]any{
			keys.IndexNameKey: idx.collection,
		})

		test.EqOp(t, "abc", results[0].ID)
		// Cosine similarity 0.95 is converted to a distance (1 - 0.95) so that lower
		// means closer, matching the pgvector provider and the interface contract.
		test.InDelta(t, 0.05, float64(results[0].Distance), 0.001)
		must.NotNil(t, results[0].Metadata)
		test.EqOp(t, "doc", results[0].Metadata.Kind)
		test.EqOp(t, "hello", results[0].Metadata.Title)

		test.EqOp(t, "def", results[1].ID)
		test.Nil(t, results[1].Metadata)
	})

	T.Run("query with numeric ID", func(t *testing.T) {
		t.Parallel()
		searchResp := `{"result":[{"id":42,"score":0.5,"payload":null}]}`
		idx := buildStubIndex(t, &qdrantStub{pointsSearchBody: searchResp}, nil)

		results, err := idx.Query(t.Context(), vectorsearch.QueryRequest{Embedding: []float32{1, 0, 0}, TopK: 1})
		must.NoError(t, err)
		must.SliceLen(t, 1, results)
		test.EqOp(t, "42", results[0].ID)
	})

	T.Run("query with filter", func(t *testing.T) {
		t.Parallel()
		var gotBody map[string]any
		srv := httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
			if r.Method == http.MethodPost && strings.Contains(r.URL.Path, "/points/search") {
				_ = json.NewDecoder(r.Body).Decode(&gotBody)
				w.WriteHeader(http.StatusOK)
				_, _ = w.Write([]byte(`{"result":[]}`))
				return
			}
			w.WriteHeader(http.StatusOK)
			_, _ = w.Write([]byte(collectionBody))
		}))
		t.Cleanup(srv.Close)

		idx, err := NewIndexManager[doc](
			t.Context(),
			&Config{BaseURL: srv.URL, Dimension: 3, Metric: vectorsearch.DistanceCosine, Timeout: config.Duration(time.Second)},
			"test",
			cbnoop.NewCircuitBreaker(),
		)
		must.NoError(t, err)

		im := idx
		obs := observability.NewRecordingObserverWithValues(map[string]any{keys.IndexNameKey: im.collection})
		im.o11y = obs

		filter := map[string]any{"must": []any{map[string]any{"key": "kind", "match": map[string]any{"value": "doc"}}}}
		_, err = im.Query(t.Context(), vectorsearch.QueryRequest{Embedding: []float32{1, 0, 0}, TopK: 5, Filter: searchfilter.Eq("kind", "doc")})
		must.NoError(t, err)
		must.NotNil(t, gotBody)
		test.Eq(t, any(filter), gotBody["filter"])

		obs.ObservedOperationWithData(t, map[string]any{
			keys.IndexNameKey:         im.collection,
			keys.SearchFilterShapeKey: "kind[1]",
		})
	})

	T.Run("server returns error status", func(t *testing.T) {
		t.Parallel()
		idx, obs := buildRecordingIndex(t, &qdrantStub{pointsSearchStatus: http.StatusInternalServerError}, nil)
		_, err := idx.Query(t.Context(), vectorsearch.QueryRequest{Embedding: []float32{1, 0, 0}, TopK: 5})
		must.Error(t, err)
		must.ErrorIs(t, err, ErrUnexpectedStatus)

		op := obs.ObservedOperationWithData(t, map[string]any{
			keys.IndexNameKey: idx.collection,
		})
		must.SliceLen(t, 1, op.Errors)
	})

	T.Run("invalid JSON response", func(t *testing.T) {
		t.Parallel()
		idx := buildStubIndex(t, &qdrantStub{pointsSearchBody: `{not json`}, nil)
		_, err := idx.Query(t.Context(), vectorsearch.QueryRequest{Embedding: []float32{1, 0, 0}, TopK: 5})
		must.Error(t, err)
	})

	T.Run("invalid payload in response", func(t *testing.T) {
		t.Parallel()
		// payload is a string where a doc struct is expected
		searchResp := `{"result":[{"id":"x","score":0.5,"payload":"not-a-doc"}]}`
		idx := buildStubIndex(t, &qdrantStub{pointsSearchBody: searchResp}, nil)
		_, err := idx.Query(t.Context(), vectorsearch.QueryRequest{Embedding: []float32{1, 0, 0}, TopK: 5})
		must.Error(t, err)
	})

	T.Run("unsupported ID type in response", func(t *testing.T) {
		t.Parallel()
		searchResp := `{"result":[{"id":true,"score":0.5,"payload":null}]}`
		idx := buildStubIndex(t, &qdrantStub{pointsSearchBody: searchResp}, nil)
		_, err := idx.Query(t.Context(), vectorsearch.QueryRequest{Embedding: []float32{1, 0, 0}, TopK: 5})
		must.Error(t, err)
	})

	T.Run("unreachable server", func(t *testing.T) {
		t.Parallel()
		stub := &qdrantStub{}
		srv := httptest.NewServer(stub)
		idx, err := NewIndexManager[doc](
			t.Context(),
			&Config{BaseURL: srv.URL, Dimension: 3, Metric: vectorsearch.DistanceCosine, Timeout: config.Duration(time.Second)},
			"test",
			cbnoop.NewCircuitBreaker(),
		)
		must.NoError(t, err)
		srv.Close()

		_, err = idx.Query(t.Context(), vectorsearch.QueryRequest{Embedding: []float32{1, 0, 0}, TopK: 5})
		must.Error(t, err)
	})
}

func TestConfig_ValidateWithContext(T *testing.T) {
	T.Parallel()

	T.Run("nil config", func(t *testing.T) {
		t.Parallel()
		var cfg *Config
		err := cfg.ValidateWithContext(t.Context())
		must.ErrorIs(t, err, platformerrors.ErrNilInputParameter)
	})

	T.Run("valid config", func(t *testing.T) {
		t.Parallel()
		cfg := &Config{
			BaseURL:   "http://localhost:6333",
			Dimension: 128,
			Metric:    vectorsearch.DistanceCosine,
		}
		must.NoError(t, cfg.ValidateWithContext(t.Context()))
	})

	T.Run("missing base URL", func(t *testing.T) {
		t.Parallel()
		cfg := &Config{
			Dimension: 128,
			Metric:    vectorsearch.DistanceCosine,
		}
		must.Error(t, cfg.ValidateWithContext(t.Context()))
	})

	T.Run("missing dimension", func(t *testing.T) {
		t.Parallel()
		cfg := &Config{
			BaseURL: "http://localhost:6333",
			Metric:  vectorsearch.DistanceCosine,
		}
		must.Error(t, cfg.ValidateWithContext(t.Context()))
	})

	T.Run("missing metric takes the default", func(t *testing.T) {
		t.Parallel()
		cfg := &Config{
			BaseURL:   "http://localhost:6333",
			Dimension: 128,
		}
		must.NoError(t, cfg.ValidateWithContext(t.Context()))
	})

	T.Run("invalid metric value", func(t *testing.T) {
		t.Parallel()
		cfg := &Config{
			BaseURL:   "http://localhost:6333",
			Dimension: 128,
			Metric:    "invalid",
		}
		must.Error(t, cfg.ValidateWithContext(t.Context()))
	})

	T.Run("all valid metrics pass", func(t *testing.T) {
		t.Parallel()
		for _, m := range []vectorsearch.DistanceMetric{
			vectorsearch.DistanceCosine,
			vectorsearch.DistanceDotProduct,
			vectorsearch.DistanceEuclidean,
		} {
			cfg := &Config{
				BaseURL:   "http://localhost:6333",
				Dimension: 128,
				Metric:    m,
			}
			must.NoError(t, cfg.ValidateWithContext(t.Context()), must.Sprintf("metric %q should be valid", m))
		}
	})
}

// --------- container-backed integration tests ---------

// runWithContainerBackedQdrant boots a qdrant container and hands the suite a
// Config pointed at it. containers.Run owns the container.
func runWithContainerBackedQdrant(tb testing.TB, fn func(cfg *Config)) {
	tb.Helper()

	containers.Run(tb,
		func(ctx context.Context) (testcontainers.Container, error) {
			return testcontainers.GenericContainer(ctx, testcontainers.GenericContainerRequest{
				Image:        qdrantImage,
				ExposedPorts: []string{"6333/tcp"},
				WaitingFor:   wait.ForHTTP("/readyz").WithPort("6333/tcp").WithStartupTimeout(2 * time.Minute),
				Started:      true,
			})
		},
		func(ctx context.Context, container testcontainers.Container) {
			host, err := container.Host(ctx)
			must.NoError(tb, err)

			port, err := container.MappedPort(ctx, "6333/tcp")
			must.NoError(tb, err)

			fn(&Config{
				BaseURL:   "http://" + net.JoinHostPort(host, port.Port()),
				Dimension: 3,
				Metric:    vectorsearch.DistanceCosine,
				Timeout:   config.Duration(30 * time.Second),
			})
		},
	)
}

func TestConfig_WithDefaults(T *testing.T) {
	T.Parallel()

	T.Run("fills in what is unset", func(t *testing.T) {
		t.Parallel()

		cfg := Config{BaseURL: "http://localhost:6333", Dimension: 3}.WithDefaults()

		test.EqOp(t, DefaultMetric, cfg.Metric)
		test.EqOp(t, DefaultTimeout, cfg.Timeout.Duration())
	})

	T.Run("keeps what is set", func(t *testing.T) {
		t.Parallel()

		cfg := Config{BaseURL: "http://localhost:6333", Dimension: 3, Metric: vectorsearch.DistanceDotProduct, Timeout: config.Duration(time.Second)}

		test.EqOp(t, cfg, cfg.WithDefaults())
	})

	T.Run("leaves the receiver alone", func(t *testing.T) {
		t.Parallel()

		cfg := Config{Dimension: 3}
		_ = cfg.WithDefaults()

		test.EqOp(t, Config{Dimension: 3}, cfg)
	})
}

func TestQdrantIndex_Container(T *testing.T) {
	T.Parallel()

	runWithContainerBackedQdrant(T, func(cfg *Config) {
		runFilterTests(T, cfg)

		provide := func(t *testing.T, name string) vectorsearch.Index[doc] {
			t.Helper()
			idx, err := NewIndexManager[doc](t.Context(), cfg, name, cbnoop.NewCircuitBreaker())
			must.NoError(t, err)
			return idx
		}

		T.Run("Upsert and Query roundtrip", func(t *testing.T) {
			t.Parallel()
			ctx := t.Context()
			idx := provide(t, "rt_"+identifiers.New())

			must.NoError(t, idx.Upsert(ctx,
				vectorsearch.Vector[doc]{ID: "11111111-1111-1111-1111-111111111111", Embedding: []float32{1, 0, 0}, Metadata: &doc{Kind: "doc", Title: "alpha"}},
				vectorsearch.Vector[doc]{ID: "22222222-2222-2222-2222-222222222222", Embedding: []float32{0, 1, 0}, Metadata: &doc{Kind: "doc", Title: "beta"}},
				vectorsearch.Vector[doc]{ID: "33333333-3333-3333-3333-333333333333", Embedding: []float32{0, 0, 1}, Metadata: &doc{Kind: "doc", Title: "gamma"}},
			))

			results, err := idx.Query(ctx, vectorsearch.QueryRequest{Embedding: []float32{1, 0, 0}, TopK: 3})
			must.NoError(t, err)
			must.SliceLen(t, 3, results)
			test.EqOp(t, "11111111-1111-1111-1111-111111111111", results[0].ID)
			must.NotNil(t, results[0].Metadata)
			test.EqOp(t, "alpha", results[0].Metadata.Title)
		})

		T.Run("numeric IDs round-trip without scientific notation", func(t *testing.T) {
			t.Parallel()
			ctx := t.Context()
			idx := provide(t, "num_"+identifiers.New())

			must.NoError(t, idx.Upsert(ctx,
				vectorsearch.Vector[doc]{ID: "10000000", Embedding: []float32{1, 0, 0}, Metadata: &doc{Kind: "doc", Title: "big"}},
			))

			results, err := idx.Query(ctx, vectorsearch.QueryRequest{Embedding: []float32{1, 0, 0}, TopK: 1})
			must.NoError(t, err)
			must.SliceLen(t, 1, results)
			test.EqOp(t, "10000000", results[0].ID)

			// The same ID string must still target that point on delete.
			must.NoError(t, idx.Delete(ctx, "10000000"))
			after, err := idx.Query(ctx, vectorsearch.QueryRequest{Embedding: []float32{1, 0, 0}, TopK: 1})
			must.NoError(t, err)
			test.SliceEmpty(t, after)
		})

		T.Run("numeric IDs past 2^53 round-trip exactly", func(t *testing.T) {
			t.Parallel()
			ctx := t.Context()
			idx := provide(t, "bignum_"+identifiers.New())
			const id = "9007199254740993"

			must.NoError(t, idx.Upsert(ctx, vectorsearch.Vector[doc]{ID: id, Embedding: []float32{1, 0, 0}}))

			results, err := idx.Query(ctx, vectorsearch.QueryRequest{Embedding: []float32{1, 0, 0}, TopK: 1})
			must.NoError(t, err)
			must.SliceLen(t, 1, results)
			test.EqOp(t, id, results[0].ID)

			must.NoError(t, idx.Delete(ctx, results[0].ID))
			after, err := idx.Query(ctx, vectorsearch.QueryRequest{Embedding: []float32{1, 0, 0}, TopK: 1})
			must.NoError(t, err)
			test.SliceEmpty(t, after)
		})

		T.Run("string IDs are found and deleted under the original", func(t *testing.T) {
			t.Parallel()
			ctx := t.Context()
			idx := provide(t, "xid_"+identifiers.New())
			id, bare := identifiers.New(), identifiers.New()

			must.NoError(t, idx.Upsert(ctx,
				vectorsearch.Vector[doc]{ID: id, Embedding: []float32{1, 0, 0}, Metadata: &doc{Kind: "doc", Title: "alpha"}},
				vectorsearch.Vector[doc]{ID: bare, Embedding: []float32{0, 1, 0}},
			))
			// A second upsert of the same ID replaces the point.
			must.NoError(t, idx.Upsert(ctx, vectorsearch.Vector[doc]{ID: id, Embedding: []float32{1, 0, 0}, Metadata: &doc{Kind: "doc", Title: "beta"}}))

			results, err := idx.Query(ctx, vectorsearch.QueryRequest{Embedding: []float32{1, 0, 0}, TopK: 10})
			must.NoError(t, err)
			must.SliceLen(t, 2, results)
			test.EqOp(t, id, results[0].ID)
			test.Eq(t, &doc{Kind: "doc", Title: "beta"}, results[0].Metadata)
			test.EqOp(t, bare, results[1].ID)

			must.NoError(t, idx.Delete(ctx, id))
			after, err := idx.Query(ctx, vectorsearch.QueryRequest{Embedding: []float32{1, 0, 0}, TopK: 10})
			must.NoError(t, err)
			must.SliceLen(t, 1, after)
			test.EqOp(t, bare, after[0].ID)
		})

		T.Run("two spellings of one integer or UUID are two points", func(t *testing.T) {
			t.Parallel()

			for name, ids := range map[string][2]string{
				"integer": {"7", "007"},
				"uuid":    {"6f0b8a5e-3c1d-4e57-9a42-d7b1c05e8f36", "6F0B8A5E-3C1D-4E57-9A42-D7B1C05E8F36"},
			} {
				t.Run(name, func(t *testing.T) {
					t.Parallel()
					ctx := t.Context()
					idx := provide(t, "spelling_"+identifiers.New())
					canonical, other := ids[0], ids[1]

					must.NoError(t, idx.Upsert(ctx,
						vectorsearch.Vector[doc]{ID: canonical, Embedding: []float32{1, 0, 0}},
						vectorsearch.Vector[doc]{ID: other, Embedding: []float32{0, 1, 0}},
					))

					results, err := idx.Query(ctx, vectorsearch.QueryRequest{Embedding: []float32{1, 0, 0}, TopK: 10})
					must.NoError(t, err)
					must.SliceLen(t, 2, results)
					test.EqOp(t, canonical, results[0].ID)
					test.EqOp(t, other, results[1].ID)

					must.NoError(t, idx.Delete(ctx, other))
					after, err := idx.Query(ctx, vectorsearch.QueryRequest{Embedding: []float32{1, 0, 0}, TopK: 10})
					must.NoError(t, err)
					must.SliceLen(t, 1, after)
					test.EqOp(t, canonical, after[0].ID)
				})
			}
		})

		T.Run("an existing collection of another shape is refused", func(t *testing.T) {
			t.Parallel()
			name := "shape_" + identifiers.New()
			provide(t, name)

			wider := *cfg
			wider.Dimension = 4
			_, err := NewIndexManager[doc](t.Context(), &wider, name, cbnoop.NewCircuitBreaker())
			must.ErrorIs(t, err, vectorsearch.ErrIndexMismatch)
			test.StrContains(t, err.Error(), "has dimension 3, config has dimension 4")

			for _, metric := range []vectorsearch.DistanceMetric{vectorsearch.DistanceDotProduct, vectorsearch.DistanceEuclidean} {
				other := *cfg
				other.Metric = metric
				_, err = NewIndexManager[doc](t.Context(), &other, name, cbnoop.NewCircuitBreaker())
				test.ErrorIs(t, err, vectorsearch.ErrIndexMismatch)

				// And every metric this package can create is one it recognizes.
				for range 2 {
					_, err = NewIndexManager[doc](t.Context(), &other, name+string(metric), cbnoop.NewCircuitBreaker())
					test.NoError(t, err)
				}
			}
		})

		T.Run("TopK is respected", func(t *testing.T) {
			t.Parallel()
			ctx := t.Context()
			idx := provide(t, "topk_"+identifiers.New())

			must.NoError(t, idx.Upsert(ctx,
				vectorsearch.Vector[doc]{ID: "11111111-aaaa-aaaa-aaaa-111111111111", Embedding: []float32{1, 0, 0}},
				vectorsearch.Vector[doc]{ID: "22222222-aaaa-aaaa-aaaa-222222222222", Embedding: []float32{0, 1, 0}},
				vectorsearch.Vector[doc]{ID: "33333333-aaaa-aaaa-aaaa-333333333333", Embedding: []float32{0, 0, 1}},
			))

			results, err := idx.Query(ctx, vectorsearch.QueryRequest{Embedding: []float32{1, 0, 0}, TopK: 2})
			must.NoError(t, err)
			test.SliceLen(t, 2, results)
		})

		T.Run("filter is applied", func(t *testing.T) {
			t.Parallel()
			ctx := t.Context()
			idx := provide(t, "filt_"+identifiers.New())

			must.NoError(t, idx.Upsert(ctx,
				vectorsearch.Vector[doc]{ID: "11111111-bbbb-bbbb-bbbb-111111111111", Embedding: []float32{1, 0, 0}, Metadata: &doc{Kind: "doc"}},
				vectorsearch.Vector[doc]{ID: "22222222-bbbb-bbbb-bbbb-222222222222", Embedding: []float32{1, 0, 0}, Metadata: &doc{Kind: "image"}},
			))

			results, err := idx.Query(ctx, vectorsearch.QueryRequest{Embedding: []float32{1, 0, 0}, TopK: 10, Filter: searchfilter.Eq("kind", "doc")})
			must.NoError(t, err)
			must.SliceLen(t, 1, results)
			must.NotNil(t, results[0].Metadata)
			test.EqOp(t, "doc", results[0].Metadata.Kind)
		})

		T.Run("Query rejects empty embedding", func(t *testing.T) {
			t.Parallel()
			ctx := t.Context()
			idx := provide(t, "emb_"+identifiers.New())

			_, err := idx.Query(ctx, vectorsearch.QueryRequest{Embedding: nil, TopK: 5})
			must.ErrorIs(t, err, vectorsearch.ErrEmptyEmbedding)
		})

		T.Run("Query rejects wrong dimension", func(t *testing.T) {
			t.Parallel()
			ctx := t.Context()
			idx := provide(t, "dim_"+identifiers.New())

			_, err := idx.Query(ctx, vectorsearch.QueryRequest{Embedding: []float32{1, 0}, TopK: 5})
			must.ErrorIs(t, err, vectorsearch.ErrDimensionMismatch)
		})

		T.Run("Delete removes specific points", func(t *testing.T) {
			t.Parallel()
			ctx := t.Context()
			idx := provide(t, "del_"+identifiers.New())

			must.NoError(t, idx.Upsert(ctx,
				vectorsearch.Vector[doc]{ID: "11111111-cccc-cccc-cccc-111111111111", Embedding: []float32{1, 0, 0}},
				vectorsearch.Vector[doc]{ID: "22222222-cccc-cccc-cccc-222222222222", Embedding: []float32{0, 1, 0}},
			))

			must.NoError(t, idx.Delete(ctx, "11111111-cccc-cccc-cccc-111111111111"))

			results, err := idx.Query(ctx, vectorsearch.QueryRequest{Embedding: []float32{0, 1, 0}, TopK: 10})
			must.NoError(t, err)
			must.SliceLen(t, 1, results)
			test.EqOp(t, "22222222-cccc-cccc-cccc-222222222222", results[0].ID)
		})

		T.Run("Wipe empties the collection", func(t *testing.T) {
			t.Parallel()
			ctx := t.Context()
			idx := provide(t, "wipe_"+identifiers.New())

			must.NoError(t, idx.Upsert(ctx,
				vectorsearch.Vector[doc]{ID: "11111111-dddd-dddd-dddd-111111111111", Embedding: []float32{1, 0, 0}},
			))
			must.NoError(t, idx.Wipe(ctx))

			results, err := idx.Query(ctx, vectorsearch.QueryRequest{Embedding: []float32{1, 0, 0}, TopK: 10})
			must.NoError(t, err)
			test.SliceEmpty(t, results)

			// Confirm the collection still accepts writes after wipe.
			must.NoError(t, idx.Upsert(ctx,
				vectorsearch.Vector[doc]{ID: "22222222-dddd-dddd-dddd-222222222222", Embedding: []float32{1, 0, 0}},
			))
		})

		T.Run("NewIndexManager is idempotent", func(t *testing.T) {
			t.Parallel()
			ctx := t.Context()
			name := "idem_" + identifiers.New()
			idx1, err := NewIndexManager[doc](ctx, cfg, name, cbnoop.NewCircuitBreaker())
			must.NoError(t, err)
			idx2, err := NewIndexManager[doc](ctx, cfg, name, cbnoop.NewCircuitBreaker())
			must.NoError(t, err)

			must.NoError(t, idx1.Upsert(ctx, vectorsearch.Vector[doc]{ID: "11111111-eeee-eeee-eeee-111111111111", Embedding: []float32{1, 0, 0}}))

			results, err := idx2.Query(ctx, vectorsearch.QueryRequest{Embedding: []float32{1, 0, 0}, TopK: 1})
			must.NoError(t, err)
			must.SliceLen(t, 1, results)
		})
	})
}
