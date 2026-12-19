// Package noop is the textsearch.Index for a service with no search cluster:
// Index, Delete, and Wipe all succeed and keep nothing, and Search returns zero
// hits.
//
// Writes succeeding is what makes it usable — a handler that indexes a document
// after saving it needs no branch — and it is equally what makes it quiet, since
// a document that never reached Elasticsearch or Algolia looks exactly like one
// that did. The empty results carry no next cursor, so a caller paging through
// them terminates on the first call instead of looping over nothing.
//
// search/text/config builds it only for the "noop" provider name, which its
// validation requires rather than defaults to.
package noop

import (
	"context"

	textsearch "github.com/primandproper/primitives-go/v3/search/text"
)

var _ textsearch.Index[any] = (*IndexManager[any])(nil)

// IndexManager is the textsearch.Index that keeps nothing and finds nothing.
type IndexManager[T any] struct{}

// NewIndexManager returns a no-op Index.
func NewIndexManager[T any]() *IndexManager[T] {
	return &IndexManager[T]{}
}

// Search is a no-op method. It returns no hits and no next cursor, so a caller
// paging through results terminates on the first call rather than looping.
func (*IndexManager[T]) Search(context.Context, textsearch.SearchRequest) (*textsearch.SearchResults[T], error) {
	return &textsearch.SearchResults[T]{Hits: []*T{}}, nil
}

// Index is a no-op method.
func (*IndexManager[T]) Index(context.Context, string, any) error {
	return nil
}

// Delete is a no-op method.
func (*IndexManager[T]) Delete(context.Context, string) error {
	return nil
}

// Wipe is a no-op method.
func (*IndexManager[T]) Wipe(context.Context) error {
	return nil
}
