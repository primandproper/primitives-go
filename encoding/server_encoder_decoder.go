package encoding

import (
	"bytes"
	"context"
	"encoding/json"
	"encoding/xml"
	"io"
	"net/http"
	"slices"

	"github.com/primandproper/primitives-go/v3/errors"
	"github.com/primandproper/primitives-go/v3/internal/cbormode"
	"github.com/primandproper/primitives-go/v3/observability"
	"github.com/primandproper/primitives-go/v3/observability/keys"
	"github.com/primandproper/primitives-go/v3/panicking"

	"github.com/BurntSushi/toml"
	"go.yaml.in/yaml/v4"
)

const (
	// ContentTypeHeaderKey is the HTTP standard header name for content type.
	ContentTypeHeaderKey = "Content-type"

	o11yName = "server_encoder_decoder"

	contentTypeKey = "content_type"

	contentTypeXML  = "application/xml"
	contentTypeJSON = "application/json"
	contentTypeTOML = "application/toml"
	contentTypeYAML = "application/yaml"
	contentTypeCBOR = "application/cbor"
)

type (
	// ServerEncoderDecoder is an interface that allows for multiple implementations of HTTP response formats.
	ServerEncoderDecoder interface {
		RespondWithData(ctx context.Context, res http.ResponseWriter, val any)
		EncodeResponseWithStatus(ctx context.Context, res http.ResponseWriter, val any, statusCode int)
		DecodeRequest(ctx context.Context, req *http.Request, dest any) error
		DecodeBytes(ctx context.Context, payload []byte, dest any) error
		MustEncode(ctx context.Context, v any) []byte
		MustEncodeJSON(ctx context.Context, v any) []byte
	}

	// EncoderDecoder is our concrete implementation of ServerEncoderDecoder,
	// speaking one ContentType for its whole life, and decoding requests in that
	// one and any WithAcceptedContentTypes added. It is exported, and returned
	// by NewServerEncoderDecoder, so a caller can depend on the encoder it built
	// rather than on the ServerEncoderDecoder seam.
	EncoderDecoder struct {
		o11y        observability.Observer
		panicker    panicking.Panicker
		contentType ContentType
		// accepted are the content types DecodeRequest takes besides contentType.
		accepted []ContentType
	}

	decoder interface {
		Decode(v any) error
	}
)

var _ ServerEncoderDecoder = (*EncoderDecoder)(nil)

type tomlDecoder struct {
	reader io.Reader
}

func newTomlDecoder(reader io.Reader) decoder {
	return &tomlDecoder{reader: reader}
}

func (t *tomlDecoder) Decode(v any) error {
	x, err := io.ReadAll(t.reader)
	if err != nil {
		return err
	}

	return toml.Unmarshal(x, v)
}

// jsonDecoder decodes a request or a DecodeBytes payload, strictly: this
// module's own clients shape those, so an unknown field is a mistake.
type jsonDecoder struct {
	reader io.Reader
}

func (j *jsonDecoder) Decode(v any) error {
	return decodeJSON(j.reader, rejectUnknownFields, v)
}

// yamlDecoder reads all of its input before parsing it, so that a read error
// reaches the caller as it is, wherever in the input it happens. One of them is
// the *http.MaxBytesError that makes an oversized body a 413 rather than a 400.
type yamlDecoder struct {
	reader io.Reader
}

func (y *yamlDecoder) Decode(v any) error {
	x, err := io.ReadAll(y.reader)
	if err != nil {
		return err
	}

	return yaml.NewDecoder(bytes.NewReader(x)).Decode(v)
}

// decoderFor returns the streaming decoder for a content type.
//
// JSON is a case like any other rather than the default: a content type this
// package does not implement is ErrUnsupportedContentType, not a JSON decoder
// quietly pointed at somebody else's wire format.
func decoderFor(ct ContentType, r io.Reader) (decoder, error) {
	switch ct {
	case ContentTypeJSON:
		return &jsonDecoder{reader: r}, nil
	case ContentTypeXML:
		return xml.NewDecoder(r), nil
	case ContentTypeTOML:
		return newTomlDecoder(r), nil
	case ContentTypeYAML:
		return &yamlDecoder{reader: r}, nil
	case ContentTypeCBOR:
		return cbormode.NewDecoder(r), nil
	default:
		return nil, errors.Wrapf(ErrUnsupportedContentType, "decoding %q", ct)
	}
}

// DecodeBytes decodes bytes into values, in this encoder's own content type. JSON
// is decoded as strictly as DecodeRequest decodes it.
func (e *EncoderDecoder) DecodeBytes(ctx context.Context, data []byte, dest any) error {
	_, op := e.o11y.Begin(ctx, observability.WithValue(keys.LengthKey, len(data)))
	defer op.End()

	d, err := decoderFor(e.contentType, bytes.NewReader(data))
	if err != nil {
		return observability.PrepareError(err, op.Span(), "decoding content")
	}

	return d.Decode(dest)
}

// encodeResponse encodes responses.
func (e *EncoderDecoder) encodeResponse(ctx context.Context, res http.ResponseWriter, v any, statusCode int) {
	_, op := e.o11y.Begin(ctx, observability.WithValue(keys.ResponseStatusKey, statusCode))
	defer op.End()

	// Marshaled before anything is written. A response this encoder cannot
	// produce is a server fault, and a 200 with an empty body would tell the
	// client the opposite — which is not recoverable once the status is out.
	out, err := e.marshal(v)
	if err != nil {
		op.Acknowledge(err, "encoding response")
		res.WriteHeader(http.StatusInternalServerError)

		return
	}

	// choose the encoder from the configured content type, not the writer's pre-set header,
	// so a configured encoder is honored even when the handler never sets a header.
	res.Header().Set(ContentTypeHeaderKey, e.contentType.String())
	res.WriteHeader(statusCode)

	if _, err = res.Write(out); err != nil {
		op.Acknowledge(err, "writing response")
	}
}

// marshal renders v in this encoder's content type.
func (e *EncoderDecoder) marshal(v any) ([]byte, error) {
	marshalFunc, err := marshalFuncFor(e.contentType)
	if err != nil {
		return nil, err
	}

	return marshalFunc(v)
}

func (e *EncoderDecoder) MustEncodeJSON(ctx context.Context, v any) []byte {
	_, op := e.o11y.Begin(ctx)
	defer op.End()

	out, err := json.Marshal(v)
	if err != nil {
		e.panicker.Panic(errors.Wrap(err, "encoding JSON content"))
	}

	return out
}

// MustEncode encodes data or else.
func (e *EncoderDecoder) MustEncode(ctx context.Context, v any) []byte {
	_, op := e.o11y.Begin(ctx)
	defer op.End()

	out, err := e.marshal(v)
	if err != nil {
		e.panicker.Panic(errors.Wrapf(err, "encoding %s content", e.contentType))
	}

	return out
}

// RespondWithData encodes successful responses with data.
func (e *EncoderDecoder) RespondWithData(ctx context.Context, res http.ResponseWriter, v any) {
	ctx, op := e.o11y.Begin(ctx)
	defer op.End()

	e.encodeResponse(ctx, res, v, http.StatusOK)
}

// EncodeResponseWithStatus encodes responses and writes the provided status to the response.
//
// A value that cannot be marshaled is answered 500 with no body, whatever status
// was provided.
func (e *EncoderDecoder) EncodeResponseWithStatus(ctx context.Context, res http.ResponseWriter, v any, statusCode int) {
	ctx, op := e.o11y.Begin(ctx)
	defer op.End()

	e.encodeResponse(ctx, res, v, statusCode)
}

// requestContentType resolves the content type to decode a request body as.
//
// No Content-Type header means this encoder's own type: a request may
// legitimately omit it. A header that is present has to name an accepted type,
// exactly once. Reading anything else as this encoder's type would let a
// cross-origin page send a body as text/plain, which browsers send without a
// CORS preflight.
func (e *EncoderDecoder) requestContentType(header http.Header) (ContentType, error) {
	values := header.Values(ContentTypeHeaderKey)
	if len(values) == 0 {
		return e.contentType, nil
	}

	if len(values) > 1 {
		return "", errors.Wrapf(ErrUnsupportedContentType, "request has %d Content-Type headers", len(values))
	}

	ct, err := ParseContentType(values[0])
	if err != nil {
		return "", err
	}

	if ct != e.contentType && !slices.Contains(e.accepted, ct) {
		return "", errors.Wrapf(ErrUnsupportedContentType, "request body is %q", ct)
	}

	return ct, nil
}

// DecodeRequest decodes request bodies into values.
//
// It accepts this encoder's own content type, a request with no Content-Type
// header, which is read as that type, and whatever WithAcceptedContentTypes
// added. Any other header is ErrUnsupportedContentType, which errors/http maps
// to 415, and the body is not read.
//
// JSON is decoded strictly: an unknown field is an error, and so is anything but
// whitespace after the first value.
//
// It puts no limit on the body's size. The routing package does that.
func (e *EncoderDecoder) DecodeRequest(ctx context.Context, req *http.Request, v any) error {
	_, op := e.o11y.Begin(ctx)
	defer op.End()

	defer func() {
		if err := req.Body.Close(); err != nil {
			op.Logger().Error("closing request body", err)
		}
	}()

	ct, err := e.requestContentType(req.Header)
	if err != nil {
		return observability.PrepareError(err, op.Span(), "decoding request")
	}

	d, err := decoderFor(ct, req.Body)
	if err != nil {
		return observability.PrepareError(err, op.Span(), "decoding request")
	}

	return d.Decode(v)
}

// ContentType is the content type this encoder speaks: the one it writes, and the
// one it reads a request with no Content-Type header as.
//
// It is not part of ServerEncoderDecoder. The routing package looks for it on the
// encoder it is given, to document request bodies as a type that encoder accepts.
func (e *EncoderDecoder) ContentType() ContentType {
	return e.contentType
}

// NewServerEncoderDecoder provides a ServerEncoderDecoder.
//
// As with NewClientEncoder, an unsupported ContentType is reported from every
// operation as ErrUnsupportedContentType rather than silently served as JSON.
// Resolve configuration through ParseContentType, which refuses it up front.
func NewServerEncoderDecoder(contentType ContentType, opts ...Option) *EncoderDecoder {
	cfg := newOptions(opts)

	return &EncoderDecoder{
		// An encoder/decoder speaks one content type for its whole life, and every
		// operation below is about it, so it is stated once here. Previously only
		// DecodeBytes recorded it, which is exactly the "set at some call sites and
		// forgotten at the rest" case this constructor exists for.
		o11y: observability.NewObserverWithValues(o11yName, cfg.logger, cfg.tracerProvider,
			map[string]any{contentTypeKey: contentType.String()}),
		panicker:    panicking.NewProductionPanicker(),
		contentType: contentType,
		accepted:    cfg.acceptedContentTypes,
	}
}
