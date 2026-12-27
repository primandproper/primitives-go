/*
Package encoding turns values into bytes and back, in a content type chosen by
configuration rather than by the call site.

It is not an HTTP package. HTTP was its first consumer and ServerEncoderDecoder
still speaks in http.ResponseWriter and *http.Request, but the rest of the
surface is transport-free and is meant to be used by anything that needs to
encode data — queue payloads, cache entries, database columns, files on disk.
Prefer it to calling json.Marshal directly, so that the content type stays one
decision made in one place.

# Picking a type to depend on

The interfaces are layered so a caller can ask for the narrowest thing that
does its job:

  - Marshaler renders a value as bytes.
  - Unmarshaler parses bytes into a value.
  - Codec is both, plus the content type being spoken.
  - ClientEncoder is a Codec that also streams, via io.Writer and io.Reader.

Depend on Marshaler or Codec unless a transport is genuinely part of the job.

For one-off use there are package-level helpers that build an encoder for you:
Encode and Decode return errors, MustEncode and MustDecode panic, and each has
a JSON-pinned variant (EncodeJSON, DecodeJSON, and so on) for callers whose
wire format is fixed rather than configurable.

# Which content types a request may use

A server encoder decodes requests in the content type it was built for, and reads
a request with no Content-Type header as that type. Any other header is
ErrUnsupportedContentType, a 415. WithAcceptedContentTypes opts into more.

# How strictly JSON is decoded

Every JSON decode here goes through one function. Data after the first value is
always an error. Unknown fields depend on who writes the document:

  - DecodeRequest, DecodeBytes, Decode, DecodeJSON and their Must variants reject
    them. This module's own clients shape that input, so one is a mistake.
  - Encoder.Unmarshal ignores them, and so do files.Decode, the config loader and
    httpclient.Exchange, which use it. Other parties extend those documents.

The other formats have no such setting: unknown fields are ignored.

# This package does not alter the marshaler's output

Every encode path routes through one byte-oriented marshaler per content type,
so EncodeJSON(v) returns exactly what json.Marshal(v) returns. In particular no
trailing newline is appended — the streaming encoders in the standard library
add one, and this package deliberately does not use them for that reason.

That is the whole of the claim: nothing is added, removed, or reordered on the
way out. It is not a promise that a value has one canonical encoding. Some
marshalers do not offer that — CBOR does not sort map keys, so encoding the same
map twice can produce different bytes — and no caller here needs it. What is
guaranteed is the round trip: bytes produced by one content type decode back
into the value they came from. Code that wants a stable digest should hash the
bytes it stored rather than re-encoding the value to compare.

# Upgrading from v2

YAML is read and written with go.yaml.in/yaml/v4, the maintained successor to
gopkg.in/yaml.v3. A type with an UnmarshalYAML(*yaml.Node) method has to take the
new library's Node: decoding into one that takes the old Node is an error. One
whose MarshalYAML returns an old Node has to change as well, and there nothing
fails, so look for the old import path. UnmarshalYAML(func(any) error) works as
it did.

A multi-line string that starts with a line break, a space or a tab, and a map key
of "<<", now read back as they were written. In v2 some came back changed with no
error. A file v2 wrote with one of them may already hold the changed value.
*/
package encoding
