package images

// The image/gif, image/jpeg and image/png imports are blank: they register
// their decoders so image.Decode can sniff those formats. This note sits
// outside the import block because goimports and gci disagree about a comment
// inside one — see the same note in identity/identity_test.go.
import (
	"bytes"
	"encoding/base64"
	"fmt"
	"image"
	_ "image/gif"
	_ "image/jpeg"
	_ "image/png"
	"io"

	"github.com/primandproper/primitives-go/v3/errors"
)

const (
	imagePNG  = "image/png"
	imageJPEG = "image/jpeg"
	imageGIF  = "image/gif"

	// formatGIF is the name image/gif registers its decoder under.
	formatGIF = "gif"

	// maxImageBytes caps the encoded image size we will read into memory.
	maxImageBytes = 32 << 20 // 32 MiB
	// maxImageDimension caps the width and height (in pixels) we will decode, guarding against
	// small files that declare enormous dimensions to force a multi-gigabyte pixel allocation.
	maxImageDimension = 10000
)

var (
	// ErrInvalidImageContentType indicates the image was of an unsupported type.
	ErrInvalidImageContentType = errors.New("invalid image content type")
	// ErrInvalidThumbnailDimensions indicates a zero width or height was requested.
	ErrInvalidThumbnailDimensions = errors.New("thumbnail width and height must both be greater than zero")
	// ErrImageTooLarge indicates the image exceeds a limit on its encoded size, dimensions, pixels
	// or frames.
	ErrImageTooLarge = errors.New("image too large")
)

// Image is a decoded, in-memory image with its detected content type.
type Image struct {
	// limits are those Decode was given, or nil for the defaults.
	limits *limits

	ContentType string
	Data        []byte
}

// Decode reads an image from r, validating that it is a supported, decodable image and
// detecting its content type from the data itself (not from any filename).
//
// An image over the limits is rejected with ErrImageTooLarge before any of its pixels are decoded.
// The defaults are DefaultMaxPixels, DefaultMaxFrames and DefaultMaxTotalPixels, and opts change them.
func Decode(r io.Reader, opts ...Option) (*Image, error) {
	data, err := io.ReadAll(io.LimitReader(r, maxImageBytes+1))
	if err != nil {
		return nil, errors.Wrap(err, "reading image data")
	}
	if len(data) > maxImageBytes {
		return nil, errors.Wrapf(ErrImageTooLarge, "image exceeds maximum size of %d bytes", maxImageBytes)
	}

	// Check what the headers declare before decoding pixels, so an oversized image is rejected before
	// it can force a huge allocation.
	l := newLimits(opts)
	cfg, format, err := l.check(data)
	if err != nil {
		return nil, err
	}
	if cfg.Width > maxImageDimension || cfg.Height > maxImageDimension {
		return nil, errors.Wrapf(ErrImageTooLarge, "image dimensions %dx%d exceed maximum of %d", cfg.Width, cfg.Height, maxImageDimension)
	}

	if _, _, err = image.Decode(bytes.NewReader(data)); err != nil {
		return nil, errors.Wrap(err, "decoding image")
	}

	contentType := "image/" + format
	switch contentType {
	case imagePNG, imageJPEG, imageGIF:
	default:
		return nil, errors.Wrapf(ErrInvalidImageContentType, "%s", contentType)
	}

	return &Image{ContentType: contentType, Data: data, limits: l}, nil
}

// DataURI returns the image encoded as a base64 data URI.
func (i *Image) DataURI() string {
	return fmt.Sprintf("data:%s;base64,%s", i.ContentType, base64.StdEncoding.EncodeToString(i.Data))
}

// Thumbnail returns a resized copy of the image, re-encoded in its original format.
//
// It enforces the limits the image was decoded with, and returns ErrImageTooLarge for one that
// exceeds them. An Image built by hand gets the defaults; pass its data through Decode to choose others.
func (i *Image) Thumbnail(width, height uint) (*Image, error) {
	t, err := newThumbnailer(i.ContentType)
	if err != nil {
		return nil, err
	}

	thumb, err := t.Thumbnail(i, width, height)
	if err != nil {
		return nil, err
	}
	thumb.limits = i.limits

	return thumb, nil
}

// checkLimits returns ErrImageTooLarge if the image exceeds its limits, without decoding its pixels.
func (i *Image) checkLimits() error {
	l := i.limits
	if l == nil {
		l = newLimits(nil)
	}

	_, _, err := l.check(i.Data)

	return err
}
