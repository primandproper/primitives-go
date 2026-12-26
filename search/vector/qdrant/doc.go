// Package qdrant implements vectorsearch.Index against a Qdrant vector database
// over its REST API. Using REST avoids vendoring the Qdrant gRPC client and its
// protobuf descriptors; the surface area we need is small.
//
// QueryRequest.Filter is rendered to must, should and must_not clauses over the
// point payload. A payload index on a filtered field makes the filter cheap, and
// is the operator's to create.
package qdrant
