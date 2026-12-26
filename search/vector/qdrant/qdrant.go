package qdrant

import (
	"bytes"
	"context"
	"encoding/json"
	"errors"
	"fmt"
	"io"
	"net/http"
	"net/url"
	"regexp"
	"strconv"
	"strings"

	"github.com/primandproper/primitives-go/v3/circuitbreaking"
	circuitbreakingcfg "github.com/primandproper/primitives-go/v3/circuitbreaking/config"
	platformerrors "github.com/primandproper/primitives-go/v3/errors"
	"github.com/primandproper/primitives-go/v3/observability"
	"github.com/primandproper/primitives-go/v3/observability/keys"
	"github.com/primandproper/primitives-go/v3/observability/metrics"
	"github.com/primandproper/primitives-go/v3/search/internal/backenderr"
	vectorsearch "github.com/primandproper/primitives-go/v3/search/vector"

	"github.com/google/uuid"
)

const serviceName = "qdrant_index"

// ErrUnexpectedStatus indicates qdrant returned a non-2xx response.
var ErrUnexpectedStatus = platformerrors.New("qdrant returned an unexpected status code")

// idNamespace is the UUID namespace that string IDs are hashed under. It is part of
// what is stored: changing it would orphan every point keyed by a string ID.
const idNamespace = "6f0b8a5e-3c1d-4e57-9a42-d7b1c05e8f36"

// originalIDKey is the payload field that holds the ID of a point whose ID had to be
// hashed. It is reserved: metadata with a field of this name has it overwritten.
const originalIDKey = "_primitives_original_id"

var idNamespaceUUID = uuid.MustParse(idNamespace)

// uuidPattern matches a UUID spelled the way qdrant spells it in a response: hyphenated
// and lowercase.
var uuidPattern = regexp.MustCompile(`^[0-9a-f]{8}-[0-9a-f]{4}-[0-9a-f]{4}-[0-9a-f]{4}-[0-9a-f]{12}$`)

// hashedID returns the point ID that an ID qdrant would refuse or respell is stored under.
func hashedID(id string) string {
	return uuid.NewSHA1(idNamespaceUUID, []byte(id)).String()
}

// pointID returns the JSON value to send as the point ID for a caller-supplied ID, and
// whether it is a hash of that ID rather than the ID itself. Qdrant takes only unsigned
// integers and UUIDs. An integer is returned as a uint64 so it serializes as a JSON
// number — qdrant rejects a numeric string like "42" — and a UUID is returned
// unchanged. Anything else, such as the xid identifiers.New() returns, becomes a UUIDv5.
//
// That includes an integer or UUID in a spelling qdrant would not give back: "007" would
// be stored as 7, sharing a point with "7", and an uppercase UUID returned in lowercase.
func pointID(id string) (value any, hashed bool, err error) {
	if id == "" {
		return nil, false, platformerrors.ErrInvalidIDProvided
	}
	if n, parseErr := strconv.ParseUint(id, 10, 64); parseErr == nil && strconv.FormatUint(n, 10) == id {
		return n, false, nil
	}
	if uuidPattern.MatchString(id) {
		return id, false, nil
	}
	return hashedID(id), true, nil
}

// scoreToDistance converts a qdrant similarity score into a distance consistent with
// the vectorsearch.QueryResult.Distance contract, where LOWER means more similar (the
// same convention the pgvector provider follows). Qdrant reports Cosine and Dot as
// similarities (higher = closer), whereas Euclid/Manhattan are already distances
// (lower = closer), so only the similarity metrics are inverted:
//   - Cosine: 1 - score  (score in [-1,1] → distance in [0,2], mirroring pgvector's <=>)
//   - Dot:    -score      (mirroring pgvector's <#> negative inner product)
//   - Euclid: score       (already a distance)
//
// distance is the qdrant distance string produced by metricToDistance.
func scoreToDistance(distance string, score float32) float32 {
	switch distance {
	case "Cosine":
		return 1 - score
	case "Dot":
		return -score
	default:
		return score
	}
}

// IndexManager is the Qdrant vectorsearch.Index. It is exported, and returned by
// NewIndexManager, so a caller who has chosen Qdrant can depend on that choice rather
// than on the seam every vector index shares.
type IndexManager[T any] struct {
	o11y           observability.Observer
	httpClient     *http.Client
	circuitBreaker circuitbreaking.CircuitBreaker
	upsertCounter  metrics.Int64Counter
	deleteCounter  metrics.Int64Counter
	wipeCounter    metrics.Int64Counter
	queryCounter   metrics.Int64Counter
	errCounter     metrics.Int64Counter
	latencyHist    metrics.Float64Histogram
	baseURL        string
	apiKey         string
	collection     string
	distance       string
	dimension      int
}

var _ vectorsearch.Index[any] = (*IndexManager[any])(nil)

// NewIndexManager builds a qdrant-backed IndexManager. The constructor creates the
// collection if there is none by that name. An existing one is left untouched, and is
// vectorsearch.ErrIndexMismatch if its vectors have another dimension or distance than
// cfg names.
func NewIndexManager[T any](
	ctx context.Context,
	cfg *Config,
	collection string,
	cb circuitbreaking.CircuitBreaker,
	opts ...Option,
) (*IndexManager[T], error) {
	if cfg == nil {
		return nil, vectorsearch.ErrNilConfig
	}
	resolved := cfg.WithDefaults()
	if err := resolved.ValidateWithContext(ctx); err != nil {
		return nil, platformerrors.Wrap(err, "validating qdrant config")
	}
	if collection == "" {
		return nil, platformerrors.ErrEmptyInputProvided
	}
	distance, err := metricToDistance(resolved.Metric)
	if err != nil {
		return nil, err
	}

	o := newOptions(opts)

	mp := metrics.EnsureMetricsProvider(o.metricsProvider)
	upsertCounter, err := mp.NewInt64Counter(fmt.Sprintf("%s_upserts", serviceName))
	if err != nil {
		return nil, platformerrors.Wrap(err, "creating upsert counter")
	}
	deleteCounter, err := mp.NewInt64Counter(fmt.Sprintf("%s_deletes", serviceName))
	if err != nil {
		return nil, platformerrors.Wrap(err, "creating delete counter")
	}
	wipeCounter, err := mp.NewInt64Counter(fmt.Sprintf("%s_wipes", serviceName))
	if err != nil {
		return nil, platformerrors.Wrap(err, "creating wipe counter")
	}
	queryCounter, err := mp.NewInt64Counter(fmt.Sprintf("%s_queries", serviceName))
	if err != nil {
		return nil, platformerrors.Wrap(err, "creating query counter")
	}
	errCounter, err := mp.NewInt64Counter(fmt.Sprintf("%s_errors", serviceName))
	if err != nil {
		return nil, platformerrors.Wrap(err, "creating error counter")
	}
	latencyHist, err := mp.NewFloat64Histogram(fmt.Sprintf("%s_latency_ms", serviceName))
	if err != nil {
		return nil, platformerrors.Wrap(err, "creating latency histogram")
	}

	im := &IndexManager[T]{
		o11y:           observability.NewObserverWithValues(fmt.Sprintf("%s_%s", serviceName, collection), o.logger, o.tracerProvider, map[string]any{keys.IndexNameKey: collection}),
		httpClient:     &http.Client{Timeout: resolved.Timeout.Duration()},
		circuitBreaker: circuitbreakingcfg.EnsureCircuitBreaker(cb, circuitbreakingcfg.WithLogger(o.logger)),
		upsertCounter:  upsertCounter,
		deleteCounter:  deleteCounter,
		wipeCounter:    wipeCounter,
		queryCounter:   queryCounter,
		errCounter:     errCounter,
		latencyHist:    latencyHist,
		baseURL:        strings.TrimRight(resolved.BaseURL, "/"),
		apiKey:         resolved.APIKey.Reveal(),
		collection:     collection,
		distance:       distance,
		dimension:      resolved.Dimension,
	}

	if ensureErr := im.ensureCollection(ctx); ensureErr != nil {
		return nil, ensureErr
	}

	return im, nil
}

func metricToDistance(m vectorsearch.DistanceMetric) (string, error) {
	switch m {
	case vectorsearch.DistanceCosine:
		return "Cosine", nil
	case vectorsearch.DistanceDotProduct:
		return "Dot", nil
	case vectorsearch.DistanceEuclidean:
		return "Euclid", nil
	default:
		return "", platformerrors.Wrapf(vectorsearch.ErrInvalidMetric, "metric %q", m)
	}
}

// ensureCollection creates the collection if it does not exist, and checks that one
// which does has the dimension and distance this index was configured with.
func (i *IndexManager[T]) ensureCollection(ctx context.Context) error {
	ctx, op := i.o11y.Begin(ctx)
	defer op.End()

	exists, err := i.checkCollection(ctx)
	if err != nil {
		i.errCounter.Add(ctx, 1)
		return op.Error(err, "checking qdrant collection")
	}
	if exists {
		return nil
	}

	body := map[string]any{
		"vectors": map[string]any{
			"size":     i.dimension,
			"distance": i.distance,
		},
	}
	status, respBody, err := i.jsonReq(ctx, http.MethodPut, i.collectionPath(""), body)
	if err != nil {
		i.errCounter.Add(ctx, 1)
		return op.Error(err, "creating qdrant collection")
	}
	if status/100 != 2 {
		i.errCounter.Add(ctx, 1)
		return op.Error(wrapStatusError(status, respBody), "creating qdrant collection")
	}
	return nil
}

// checkCollection reports whether the collection exists, and fails with
// vectorsearch.ErrIndexMismatch if it does in another shape than this index's.
func (i *IndexManager[T]) checkCollection(ctx context.Context) (exists bool, err error) {
	status, body, err := i.jsonReq(ctx, http.MethodGet, i.collectionPath(""), nil)
	if err != nil {
		return false, err
	}
	switch status {
	case http.StatusOK:
	case http.StatusNotFound:
		return false, nil
	default:
		return false, wrapStatusError(status, body)
	}

	var decoded struct {
		Result struct {
			Config struct {
				Params struct {
					// Either one vector's parameters, or a map of them by name.
					Vectors struct {
						Distance string `json:"distance"`
						Size     int    `json:"size"`
					} `json:"vectors"`
				} `json:"params"`
			} `json:"config"`
		} `json:"result"`
	}
	if err = json.Unmarshal(body, &decoded); err != nil {
		return false, platformerrors.Wrap(err, "decoding qdrant collection")
	}

	vectors := decoded.Result.Config.Params.Vectors
	switch {
	case vectors.Size == 0:
		return false, platformerrors.Wrapf(vectorsearch.ErrIndexMismatch,
			"collection %q has no unnamed vector, config has dimension %d", i.collection, i.dimension)
	case vectors.Size != i.dimension:
		return false, platformerrors.Wrapf(vectorsearch.ErrIndexMismatch,
			"collection %q has dimension %d, config has dimension %d", i.collection, vectors.Size, i.dimension)
	case vectors.Distance != i.distance:
		return false, platformerrors.Wrapf(vectorsearch.ErrIndexMismatch,
			"collection %q has distance %s, config's metric needs %s", i.collection, vectors.Distance, i.distance)
	}

	return true, nil
}

// Upsert implements vectorsearch.Index.
func (i *IndexManager[T]) Upsert(ctx context.Context, vectors ...vectorsearch.Vector[T]) error {
	ctx, op := i.o11y.Begin(ctx, observability.WithValue(keys.LengthKey, len(vectors)))
	defer op.End()

	if len(vectors) == 0 {
		return nil
	}
	if i.circuitBreaker.CannotProceed() {
		return circuitbreaking.ErrCircuitBroken
	}

	defer op.Time(ctx, nil, i.latencyHist)()

	type point struct {
		Payload any       `json:"payload,omitempty"`
		ID      any       `json:"id"`
		Vector  []float32 `json:"vector"`
	}

	points := make([]point, 0, len(vectors))
	for n := range vectors {
		v := vectors[n]
		pid, hashed, idErr := pointID(v.ID)
		if idErr != nil {
			i.errCounter.Add(ctx, 1)
			i.circuitBreaker.Succeeded() // hands the call back: the backend was never asked
			return idErr
		}
		if len(v.Embedding) == 0 {
			i.errCounter.Add(ctx, 1)
			i.circuitBreaker.Succeeded() // hands the call back: the backend was never asked
			return vectorsearch.ErrEmptyEmbedding
		}
		if len(v.Embedding) != i.dimension {
			i.errCounter.Add(ctx, 1)
			i.circuitBreaker.Succeeded() // hands the call back: the backend was never asked
			return platformerrors.Wrapf(vectorsearch.ErrDimensionMismatch, "got %d, want %d", len(v.Embedding), i.dimension)
		}
		payload := payloadFromMetadata(v.Metadata)
		if hashed {
			var payloadErr error
			if payload, payloadErr = payloadWithOriginalID(v.Metadata, v.ID); payloadErr != nil {
				i.errCounter.Add(ctx, 1)
				i.circuitBreaker.Succeeded() // hands the call back: the backend was never asked
				return op.Error(payloadErr, "building payload for id %q", v.ID)
			}
		}
		points = append(points, point{
			ID:      pid,
			Vector:  v.Embedding,
			Payload: payload,
		})
	}

	body := map[string]any{"points": points}
	status, respBody, err := i.jsonReq(ctx, http.MethodPut, i.collectionPath("/points?wait=true"), body)
	if err != nil {
		i.errCounter.Add(ctx, 1)
		circuitbreaking.Report(i.circuitBreaker, err, isUnsent)
		return op.Error(err, "upserting qdrant points")
	}
	if status/100 != 2 {
		i.errCounter.Add(ctx, 1)
		i.circuitBreaker.Failed()
		return op.Error(wrapStatusError(status, respBody), "upserting qdrant points")
	}

	i.upsertCounter.Add(ctx, int64(len(points)))
	i.circuitBreaker.Succeeded()
	return nil
}

// Delete implements vectorsearch.Index.
func (i *IndexManager[T]) Delete(ctx context.Context, ids ...string) error {
	ctx, op := i.o11y.Begin(ctx, observability.WithValue(keys.LengthKey, len(ids)))
	defer op.End()

	if len(ids) == 0 {
		return nil
	}
	if i.circuitBreaker.CannotProceed() {
		return circuitbreaking.ErrCircuitBroken
	}

	defer op.Time(ctx, nil, i.latencyHist)()

	points := make([]any, 0, len(ids))
	for _, id := range ids {
		pid, _, idErr := pointID(id)
		if idErr != nil {
			i.errCounter.Add(ctx, 1)
			i.circuitBreaker.Succeeded() // hands the call back: the backend was never asked
			return idErr
		}
		points = append(points, pid)
	}

	body := map[string]any{"points": points}
	status, respBody, err := i.jsonReq(ctx, http.MethodPost, i.collectionPath("/points/delete?wait=true"), body)
	if err != nil {
		i.errCounter.Add(ctx, 1)
		circuitbreaking.Report(i.circuitBreaker, err, isUnsent)
		return op.Error(err, "deleting qdrant points")
	}
	if status/100 != 2 {
		i.errCounter.Add(ctx, 1)
		i.circuitBreaker.Failed()
		return op.Error(wrapStatusError(status, respBody), "deleting qdrant points")
	}

	i.deleteCounter.Add(ctx, int64(len(ids)))
	i.circuitBreaker.Succeeded()
	return nil
}

// Wipe implements vectorsearch.Index. It deletes every point, by a filter with no
// conditions, and leaves the collection. Dropping and recreating it instead would lose
// settings and payload indexes made outside this package, and fail concurrent writers.
func (i *IndexManager[T]) Wipe(ctx context.Context) error {
	ctx, op := i.o11y.Begin(ctx)
	defer op.End()

	if i.circuitBreaker.CannotProceed() {
		return circuitbreaking.ErrCircuitBroken
	}

	defer op.Time(ctx, nil, i.latencyHist)()

	body := map[string]any{"filter": map[string]any{}}
	status, respBody, err := i.jsonReq(ctx, http.MethodPost, i.collectionPath("/points/delete?wait=true"), body)
	if err != nil {
		i.errCounter.Add(ctx, 1)
		circuitbreaking.Report(i.circuitBreaker, err, isUnsent)
		return op.Error(err, "wiping qdrant collection")
	}
	if status/100 != 2 {
		i.errCounter.Add(ctx, 1)
		i.circuitBreaker.Failed()
		return op.Error(wrapStatusError(status, respBody), "wiping qdrant collection")
	}

	i.wipeCounter.Add(ctx, 1)
	i.circuitBreaker.Succeeded()
	return nil
}

// Query implements vectorsearch.Index.
func (i *IndexManager[T]) Query(ctx context.Context, req vectorsearch.QueryRequest) ([]vectorsearch.QueryResult[T], error) {
	ctx, op := i.o11y.Begin(ctx)
	defer op.End()

	if len(req.Embedding) == 0 {
		return nil, vectorsearch.ErrEmptyEmbedding
	}
	if len(req.Embedding) != i.dimension {
		return nil, platformerrors.Wrapf(vectorsearch.ErrDimensionMismatch, "got %d, want %d", len(req.Embedding), i.dimension)
	}
	if req.TopK <= 0 {
		req.TopK = 10
	}
	var filter map[string]any
	if !req.Filter.IsZero() {
		expr, filterErr := req.Filter.Expression()
		if filterErr != nil {
			return nil, filterErr
		}
		if filter, filterErr = renderFilter(expr); filterErr != nil {
			return nil, filterErr
		}
		op.Set(keys.SearchFilterShapeKey, filterShape(expr))
	}
	op.Set(keys.FilterLimitKey, req.TopK)
	if i.circuitBreaker.CannotProceed() {
		return nil, circuitbreaking.ErrCircuitBroken
	}

	defer op.Time(ctx, nil, i.latencyHist)()

	body := map[string]any{
		"vector":       req.Embedding,
		"limit":        req.TopK,
		"with_payload": true,
		"with_vector":  false,
	}
	if filter != nil {
		body["filter"] = filter
	}

	status, respBody, err := i.jsonReq(ctx, http.MethodPost, i.collectionPath("/points/search"), body)
	if err != nil {
		i.errCounter.Add(ctx, 1)
		circuitbreaking.Report(i.circuitBreaker, err, isUnsent)
		return nil, op.Error(err, "qdrant search request")
	}
	if status/100 != 2 {
		i.errCounter.Add(ctx, 1)
		i.circuitBreaker.Failed()
		return nil, op.Error(wrapStatusError(status, respBody, backenderr.FilterStrings(req.Filter)...), "qdrant search request")
	}

	// Qdrant answered. Failing to decode what it answered with is not evidence
	// that it is unwell.
	i.circuitBreaker.Succeeded()

	var decoded struct {
		Result []struct {
			ID      any             `json:"id"`
			Payload json.RawMessage `json:"payload"`
			Score   float32         `json:"score"`
		} `json:"result"`
	}
	decoder := json.NewDecoder(bytes.NewReader(respBody))
	decoder.UseNumber() // an ID past 2^53 does not survive a float64
	if decodeErr := decoder.Decode(&decoded); decodeErr != nil {
		i.errCounter.Add(ctx, 1)
		return nil, op.Error(decodeErr, "decoding qdrant response")
	}

	results := make([]vectorsearch.QueryResult[T], 0, len(decoded.Result))
	for n := range decoded.Result {
		r := &decoded.Result[n]
		idStr, idErr := stringifyID(r.ID)
		if idErr != nil {
			i.errCounter.Add(ctx, 1)
			return nil, op.Error(idErr, "decoding qdrant point id")
		}
		id, payload, restoreErr := restoreOriginalID(idStr, r.Payload)
		if restoreErr != nil {
			i.errCounter.Add(ctx, 1)
			return nil, op.Error(restoreErr, "decoding qdrant payload")
		}
		meta, unmarshalErr := unmarshalPayload[T](payload)
		if unmarshalErr != nil {
			i.errCounter.Add(ctx, 1)
			return nil, op.Error(unmarshalErr, "decoding qdrant payload")
		}
		results = append(results, vectorsearch.QueryResult[T]{
			ID:       id,
			Metadata: meta,
			Distance: scoreToDistance(i.distance, r.Score),
		})
	}

	op.Set(keys.LengthKey, len(results))

	i.queryCounter.Add(ctx, 1)
	return results, nil
}

// maxResponseBytes caps the response body size we will read into memory. Qdrant
// query responses are bounded by TopK and metadata payload size, so 10MB is well
// above any reasonable result set.
const maxResponseBytes = 10 * 1024 * 1024

// unsentError marks a request that failed before anything was sent to qdrant:
// its body would not encode, or the request could not be built.
type unsentError struct{ err error }

func (e *unsentError) Error() string { return e.err.Error() }

func (e *unsentError) Unwrap() error { return e.err }

// isUnsent accepts, for circuitbreaking.Report, an error that says nothing about
// qdrant because qdrant was never asked.
func isUnsent(err error) bool {
	_, ok := errors.AsType[*unsentError](err)
	return ok
}

// jsonReq makes a JSON HTTP request and returns the status code and response body
// bytes. The response body is always closed before returning. Transport, marshal,
// and read errors are returned, the ones from before the request was sent as an
// unsentError; HTTP status errors are NOT — callers inspect the returned status
// code themselves so they can distinguish 404 from other failures.
func (i *IndexManager[T]) jsonReq(ctx context.Context, method, fullURL string, in any) (httpStatus int, respBody []byte, requestErr error) {
	var reader io.Reader
	if in != nil {
		buf, marshalErr := json.Marshal(in)
		if marshalErr != nil {
			return 0, nil, &unsentError{err: platformerrors.Wrap(marshalErr, "marshaling qdrant request body")}
		}
		reader = bytes.NewReader(buf)
	}
	req, reqErr := http.NewRequestWithContext(ctx, method, fullURL, reader)
	if reqErr != nil {
		return 0, nil, &unsentError{err: platformerrors.Wrap(reqErr, "constructing qdrant request")}
	}
	if in != nil {
		req.Header.Set("Content-Type", "application/json")
	}
	if i.apiKey != "" {
		req.Header.Set("api-key", i.apiKey)
	}

	// URL is constructed from operator-controlled config; not user input.
	resp, doErr := i.httpClient.Do(req)
	if doErr != nil {
		return 0, nil, platformerrors.Wrap(doErr, "executing qdrant request")
	}
	defer func() {
		if closeErr := resp.Body.Close(); closeErr != nil {
			i.o11y.Logger().Error("closing qdrant response body", closeErr)
		}
	}()

	body, readErr := io.ReadAll(io.LimitReader(resp.Body, maxResponseBytes))
	if readErr != nil {
		return resp.StatusCode, nil, platformerrors.Wrap(readErr, "reading qdrant response")
	}
	return resp.StatusCode, body, nil
}

// wrapStatusError formats a qdrant non-2xx status into a wrapped sentinel error. What it
// quotes of the body is bounded, and rid of searched.
func wrapStatusError(status int, body []byte, searched ...string) error {
	return platformerrors.Wrapf(ErrUnexpectedStatus, "status=%d body=%s", status, backenderr.Text(string(body), searched...))
}

func (i *IndexManager[T]) collectionPath(suffix string) string {
	return i.baseURL + "/collections/" + url.PathEscape(i.collection) + suffix
}

// payloadFromMetadata returns the value to send as the qdrant point payload, or nil
// if the metadata pointer is nil. JSON encoding handles the rest.
func payloadFromMetadata[T any](metadata *T) any {
	if metadata == nil {
		return nil
	}
	return metadata
}

// unmarshalPayload decodes a qdrant payload (raw JSON object) into *T. Empty/null
// payloads return nil so callers can distinguish "no payload" from a populated one.
//
//nolint:nilnil // (nil, nil) is the documented "no payload" signal; callers rely on it
func unmarshalPayload[T any](data json.RawMessage) (*T, error) {
	if len(data) == 0 || string(data) == "null" {
		return nil, nil
	}
	var t T
	if err := json.Unmarshal(data, &t); err != nil {
		return nil, err
	}
	return &t, nil
}

// payloadWithOriginalID returns metadata's JSON object with id added to it, for a point
// stored under a hash of id.
func payloadWithOriginalID[T any](metadata *T, id string) (any, error) {
	fields := map[string]json.RawMessage{}
	if metadata != nil {
		encoded, err := json.Marshal(metadata)
		if err != nil {
			return nil, platformerrors.Wrap(err, "encoding metadata")
		}
		if err = json.Unmarshal(encoded, &fields); err != nil {
			return nil, platformerrors.Wrap(err, "metadata must encode to a JSON object")
		}
		if fields == nil { // metadata encoded to null
			fields = map[string]json.RawMessage{}
		}
	}

	encodedID, err := json.Marshal(id)
	if err != nil {
		return nil, platformerrors.Wrap(err, "encoding id")
	}
	fields[originalIDKey] = encodedID

	return fields, nil
}

// restoreOriginalID returns the ID a point was upserted under and its payload without
// the field that recorded it. A payload whose field does not hash to pointID did not get
// it from this package, and is returned as it is.
func restoreOriginalID(pointID string, payload json.RawMessage) (id string, rest json.RawMessage, err error) {
	if !bytes.Contains(payload, []byte(originalIDKey)) {
		return pointID, payload, nil
	}

	var fields map[string]json.RawMessage
	if err = json.Unmarshal(payload, &fields); err != nil {
		return "", nil, err
	}

	original, ok := decodeString(fields[originalIDKey])
	if !ok || hashedID(original) != pointID {
		return pointID, payload, nil
	}

	delete(fields, originalIDKey)
	if rest, err = json.Marshal(fields); err != nil {
		return "", nil, err
	}

	return original, rest, nil
}

// decodeString decodes a JSON string, reporting whether raw was one.
func decodeString(raw json.RawMessage) (s string, ok bool) {
	err := json.Unmarshal(raw, &s)
	return s, err == nil
}

// stringifyID converts a qdrant point ID (which is either a number or a string in
// the JSON response) to its string form. A number has to arrive as a json.Number: a
// float64 cannot hold every ID, and a rounded one names a different point.
func stringifyID(raw any) (string, error) {
	switch v := raw.(type) {
	case string:
		return v, nil
	case json.Number:
		return v.String(), nil
	default:
		return "", platformerrors.Wrapf(platformerrors.ErrEmptyInputProvided, "unexpected qdrant id type %T", raw)
	}
}
