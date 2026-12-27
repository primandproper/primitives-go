package images

import (
	"bytes"
	"image"

	"github.com/primandproper/primitives-go/v3/errors"
)

const (
	// DefaultMaxPixels is the default cap on an image's width times its height: 50 megapixels.
	DefaultMaxPixels int64 = 50_000_000
	// DefaultMaxFrames is the default cap on the number of frames in an animated GIF.
	DefaultMaxFrames = 300
	// DefaultMaxTotalPixels is the default cap on an animated GIF's width times its height times
	// its number of frames: 200 megapixels.
	DefaultMaxTotalPixels int64 = 200_000_000
)

// Option changes a limit Decode enforces. The Image that Decode returns keeps its limits, so its
// Thumbnail method enforces the same ones.
//
// A limit is applied exactly as given: zero or less rejects every image it applies to.
type Option func(*limits)

// WithMaxPixels replaces DefaultMaxPixels, the most pixels (width times height) an image may have.
// For an animated GIF this is the size of its canvas, which bounds every frame. The fixed cap of
// 10000 pixels on each side still applies.
func WithMaxPixels(n int64) Option {
	return func(l *limits) { l.maxPixels = n }
}

// WithMaxFrames replaces DefaultMaxFrames, the most frames a GIF may have.
func WithMaxFrames(n int) Option {
	return func(l *limits) { l.maxFrames = n }
}

// WithMaxTotalPixels replaces DefaultMaxTotalPixels, the most pixels (width times height times
// frames) an animated GIF may have. It does not apply to an image with a single frame, which
// WithMaxPixels alone governs.
func WithMaxTotalPixels(n int64) Option {
	return func(l *limits) { l.maxTotalPixels = n }
}

// limits bounds the work an image can demand, as read from its headers.
type limits struct {
	maxPixels      int64
	maxTotalPixels int64
	maxFrames      int
}

func newLimits(opts []Option) *limits {
	l := &limits{
		maxPixels:      DefaultMaxPixels,
		maxTotalPixels: DefaultMaxTotalPixels,
		maxFrames:      DefaultMaxFrames,
	}

	for _, opt := range opts {
		if opt != nil {
			opt(l)
		}
	}

	return l
}

// check reads the image's dimensions and frame count without decoding any pixels, and returns
// ErrImageTooLarge if they exceed the limits. It also returns what image.DecodeConfig found.
func (l *limits) check(data []byte) (cfg image.Config, format string, err error) {
	cfg, format, err = image.DecodeConfig(bytes.NewReader(data))
	if err != nil {
		return cfg, "", errors.Wrap(err, "decoding image config")
	}

	pixels := int64(cfg.Width) * int64(cfg.Height)
	if pixels > l.maxPixels {
		return cfg, format, errors.Wrapf(ErrImageTooLarge, "image of %dx%d exceeds maximum of %d pixels", cfg.Width, cfg.Height, l.maxPixels)
	}

	if format != formatGIF {
		return cfg, format, nil
	}

	// Damage after the first frame is not this check's to report: no decoder gets past it, so the
	// frames before it are all there is to bound.
	frames, _, _ := scanGIF(data) //nolint:errcheck // see above.
	if frames > l.maxFrames {
		return cfg, format, errors.Wrapf(ErrImageTooLarge, "GIF of %d frames exceeds maximum of %d", frames, l.maxFrames)
	}
	if total := pixels * int64(frames); frames > 1 && total > l.maxTotalPixels {
		return cfg, format, errors.Wrapf(ErrImageTooLarge, "GIF of %d pixels across %d frames exceeds maximum of %d", total, frames, l.maxTotalPixels)
	}

	return cfg, format, nil
}
