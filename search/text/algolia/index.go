package algolia

import (
	"context"
	"encoding/json"
	"time"

	"github.com/primandproper/primitives-go/v3/circuitbreaking"
	platformerrors "github.com/primandproper/primitives-go/v3/errors"
	"github.com/primandproper/primitives-go/v3/observability/keys"
	"github.com/primandproper/primitives-go/v3/search/internal/backenderr"
	textsearch "github.com/primandproper/primitives-go/v3/search/text"

	"github.com/algolia/algoliasearch-client-go/v3/algolia/errs"
	"github.com/algolia/algoliasearch-client-go/v3/algolia/opt"
)

const (
	objectIDKey = "objectID"
	idKey       = "id"

	// backendName tags cursors this package issues, so one cannot be resumed
	// against a different backend.
	backendName = "algolia"

	// maxSearchLimit caps a single page. Algolia's own ceiling for
	// hitsPerPage is 1000, which is far past useful.
	maxSearchLimit = 200
)

// Index implements textsearch.Index.
func (m *IndexManager[T]) Index(ctx context.Context, id string, value any) (err error) {
	ctx, op := m.o11y.Begin(ctx)
	defer op.End()

	started := time.Now()
	defer func() { m.instruments.Record(ctx, textsearch.OperationIndex, started, err) }()

	if m.circuitBreaker.CannotProceed() {
		return op.Error(circuitbreaking.ErrCircuitBroken, "indexing value")
	}

	op.Set(idKey, id)

	if id == "" {
		m.circuitBreaker.Succeeded() // hands the call back: the backend was never asked
		return op.Error(platformerrors.ErrInvalidIDProvided, "indexing value")
	}

	op.Logger().Debug("adding to index")

	jsonEncoded, err := json.Marshal(value)
	if err != nil {
		m.circuitBreaker.Succeeded() // hands the call back: the backend was never asked
		return op.Error(err, "encoding value for indexing")
	}

	var newValue map[string]any
	if err = json.Unmarshal(jsonEncoded, &newValue); err != nil {
		m.circuitBreaker.Succeeded() // hands the call back: the backend was never asked
		return op.Error(err, "decoding value for indexing")
	}

	newValue[objectIDKey] = id

	// Search fills a missing id from the object ID, so one that says the same thing
	// is not stored twice. One that says something else is the document's own data.
	if valueID, ok := newValue[idKey].(string); ok && valueID == id {
		delete(newValue, idKey)
	}

	_, err = m.client.SaveObject(newValue, ctx)
	if err = withContextError(ctx, err); err != nil {
		circuitbreaking.Report(m.circuitBreaker, err)

		return op.Error(err, "indexing value")
	}

	m.circuitBreaker.Succeeded()

	return nil
}

// Search implements our IndexSearcher interface.
func (m *IndexManager[T]) Search(ctx context.Context, req textsearch.SearchRequest) (_ *textsearch.SearchResults[T], err error) {
	ctx, op := m.o11y.Begin(ctx)
	defer op.End()

	started := time.Now()
	defer func() { m.instruments.Record(ctx, textsearch.OperationSearch, started, err) }()

	if m.circuitBreaker.CannotProceed() {
		return nil, op.Error(circuitbreaking.ErrCircuitBroken, "searching index")
	}

	op.Set(keys.SearchQueryLengthKey, len(req.Query))

	if req.Query == "" {
		m.circuitBreaker.Succeeded() // hands the call back: the backend was never asked
		return nil, op.Error(textsearch.ErrEmptyQueryProvided, "searching index")
	}

	// Algolia paginates by page number, not document offset, so that is what
	// this backend's cursor carries.
	page, err := textsearch.DecodeCursor(backendName, req.Cursor)
	if err != nil {
		// Not the backend's failure — a cursor this backend did not issue, or one
		// that has been tampered with — so it is not held against the breaker.
		// Tripping on it would take a healthy index out of service over a bad
		// request.
		m.circuitBreaker.Succeeded() // hands the call back: the backend was never asked
		return nil, op.Error(err, "decoding cursor")
	}

	hitsPerPage := textsearch.EffectiveLimit(req.Limit, maxSearchLimit)
	searchOpts := []any{ctx, opt.Page(page), opt.HitsPerPage(hitsPerPage)}

	if !req.Filter.IsZero() {
		filters, filterErr := renderFilter(req.Filter)
		if filterErr != nil {
			m.circuitBreaker.Succeeded() // hands the call back: the backend was never asked
			return nil, op.Error(filterErr, "rendering search filter")
		}

		searchOpts = append(searchOpts, opt.Filters(filters))
	}

	op.Set("search.page", page).Set("search.hitsPerPage", hitsPerPage)

	res, err := m.client.Search(req.Query, searchOpts...)
	if err = withContextError(ctx, err, append(backenderr.FilterStrings(req.Filter), req.Query)...); err != nil {
		circuitbreaking.Report(m.circuitBreaker, err)

		return nil, op.Error(err, "searching index")
	}

	// Algolia answered. Failing to decode what it answered with is not evidence
	// that it is unwell.
	m.circuitBreaker.Succeeded()

	// Algolia serves only the first paginationLimitedTo hits of a query, and answers
	// a page past them with no hits rather than an error. nbPages counts the pages it
	// will serve and nbHits every match, so matches those pages have no room for are
	// ones paging cannot reach.
	windowExceeded := res.NbHits > res.NbPages*hitsPerPage
	if page >= res.NbPages && windowExceeded {
		return nil, op.Error(textsearch.ErrResultWindowExceeded, "paginating beyond the result window")
	}

	results := []*T{}

	for _, hit := range res.Hits {
		var x *T

		if objectID, ok := hit[objectIDKey]; ok {
			// Index leaves id out when it is the object ID, and keeps one that differs.
			if _, hasID := hit[idKey]; !hasID {
				hit[idKey] = objectID
			}
			delete(hit, objectIDKey)
		}

		var encodedAsJSON []byte
		if encodedAsJSON, err = json.Marshal(hit); err != nil {
			return nil, op.Error(err, "encoding search hit")
		}

		if err = json.Unmarshal(encodedAsJSON, &x); err != nil {
			return nil, op.Error(err, "decoding search hit")
		}

		results = append(results, x)
	}

	op.Set(keys.LengthKey, len(results))
	op.Logger().Debug("search performed")

	out := &textsearch.SearchResults[T]{Hits: results}

	// NbPages is authoritative for whether another page exists; a short page is
	// not the signal, since Algolia can return fewer hits than hitsPerPage and
	// still have more pages behind it.
	//
	// When the last page Algolia will serve is not the end of the matches, it gets a
	// cursor too. An empty one would say that was everything; this one is answered
	// with ErrResultWindowExceeded.
	if next := page + 1; len(results) > 0 && (next < res.NbPages || windowExceeded) {
		if out.NextCursor, err = textsearch.EncodeCursor(backendName, next); err != nil {
			return nil, op.Error(err, "encoding next cursor")
		}
	}

	return out, nil
}

// withContextError adds ctx's error, if it has one, to what the SDK returned. The SDK
// flattens a cancellation to text, and returns no error at all when the context ends
// just as a response arrives, even though it has not read that response.
//
// The SDK's own text is bounded and rid of searched on the way.
func withContextError(ctx context.Context, err error, searched ...string) error {
	return platformerrors.Join(quoteSDKError(err, searched...), ctx.Err())
}

// sdkError is an error from the SDK with its text replaced. It answers errors.Is and
// errors.As for the original but does not unwrap to it, because a logger that prints
// the whole chain would print the original text.
type sdkError struct {
	err  error
	text string
}

func (e *sdkError) Error() string { return e.text }

func (e *sdkError) Is(target error) bool { return platformerrors.Is(e.err, target) }

func (e *sdkError) As(target any) bool { return platformerrors.As(e.err, target) }

// quoteSDKError passes err's text through backenderr.Text. The SDK quotes a body it
// could not decode in full, and a search response repeats the query.
func quoteSDKError(err error, searched ...string) error {
	if err == nil {
		return nil
	}

	text := backenderr.Text(err.Error(), searched...)
	if text == err.Error() {
		return err
	}

	return &sdkError{err: err, text: text}
}

// isMissingObjectID accepts, for circuitbreaking.Report, the SDK's refusal to
// send a request that names no object. Algolia was never asked.
func isMissingObjectID(err error) bool {
	return platformerrors.Is(err, errs.ErrMissingObjectID)
}

// Delete implements textsearch.Index.
func (m *IndexManager[T]) Delete(ctx context.Context, id string) (err error) {
	ctx, op := m.o11y.Begin(ctx)
	defer op.End()

	started := time.Now()
	defer func() { m.instruments.Record(ctx, textsearch.OperationDelete, started, err) }()

	if m.circuitBreaker.CannotProceed() {
		return op.Error(circuitbreaking.ErrCircuitBroken, "removing from index")
	}

	op.Set(idKey, id)

	_, err = m.client.DeleteObject(id, ctx)
	if err = withContextError(ctx, err); err != nil {
		circuitbreaking.Report(m.circuitBreaker, err, isMissingObjectID)

		return op.Error(err, "removing from index")
	}

	op.Logger().Debug("removed from index")

	m.circuitBreaker.Succeeded()

	return nil
}

// Wipe implements textsearch.Index.
func (m *IndexManager[T]) Wipe(ctx context.Context) (err error) {
	ctx, op := m.o11y.Begin(ctx)
	defer op.End()

	started := time.Now()
	defer func() { m.instruments.Record(ctx, textsearch.OperationWipe, started, err) }()

	if m.circuitBreaker.CannotProceed() {
		return op.Error(circuitbreaking.ErrCircuitBroken, "wiping index")
	}

	_, err = m.client.ClearObjects(ctx)
	if err = withContextError(ctx, err); err != nil {
		circuitbreaking.Report(m.circuitBreaker, err)

		return op.Error(err, "wiping index")
	}

	m.circuitBreaker.Succeeded()

	return nil
}
