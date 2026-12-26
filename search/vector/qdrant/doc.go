// Package qdrant implements vectorsearch.Index against a Qdrant vector database
// over its REST API. Using REST avoids vendoring the Qdrant gRPC client and its
// protobuf descriptors; the surface area we need is small.
//
// Qdrant takes only unsigned integers and UUIDs as point IDs. Those are used as they
// are when spelled as Qdrant returns them: no leading zeros, and hyphenated lowercase.
// Any other ID, identifiers.New()'s included, is stored under a UUIDv5 derived from it,
// with the original in the payload field _primitives_original_id; queries return the
// original and leave that field out of the metadata. So "007" and "7" are two points, and
// so are the uppercase and lowercase spellings of one UUID.
//
// QueryRequest.Filter is rendered to must, should and must_not clauses over the
// point payload. A payload index on a filtered field makes the filter cheap, and
// is the operator's to create.
package qdrant
