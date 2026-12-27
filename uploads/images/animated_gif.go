package images

import (
	"bytes"
	"encoding/binary"
	"image"
	"image/color/palette"
	"image/draw"
	"image/gif"
	"io"
	"math"

	"github.com/primandproper/primitives-go/v3/errors"

	xdraw "golang.org/x/image/draw"
)

// resizeGIF downscales every frame of a GIF to fit within width x height (preserving aspect ratio
// and, for animated GIFs, the animation), and re-encodes. Single-frame GIFs stay single-frame.
// Frames are composited onto a running canvas honoring disposal, then each output frame is emitted
// as a full frame (Disposal=None) so partial/dirty-rectangle frames re-quantize correctly.
//
// Frames are decoded, composited, scaled, quantized and encoded one at a time, so only one is ever
// held decompressed, however many there are.
func resizeGIF(data []byte, width, height uint) ([]byte, error) {
	cfg, err := gif.DecodeConfig(bytes.NewReader(data))
	if err != nil {
		return nil, errors.Wrap(err, "decoding GIF")
	}

	frames, loopCount, err := scanGIF(data)
	if err != nil {
		return nil, errors.Wrap(err, "decoding GIF")
	}
	if frames == 0 {
		return nil, errors.Wrap(errMalformedGIF, "GIF has no frames")
	}

	screen := image.Rect(0, 0, cfg.Width, cfg.Height)
	srcW, srcH := screen.Dx(), screen.Dy()
	if srcW <= 0 || srcH <= 0 {
		return nil, errors.Wrap(ErrInvalidImageContentType, "GIF has no usable frame bounds")
	}

	scale := math.Min(float64(width)/float64(srcW), float64(height)/float64(srcH))
	if scale > 1 {
		scale = 1 // never upscale
	}
	dstW := max(int(math.Round(float64(srcW)*scale)), 1)
	dstH := max(int(math.Round(float64(srcH)*scale)), 1)
	dstRect := image.Rect(0, 0, dstW, dstH)

	scanner, err := newGIFScanner(data)
	if err != nil {
		return nil, errors.Wrap(err, "decoding GIF")
	}

	out := &gifWriter{
		loopCount: loopCount,
		animated:  frames > 1,
		config:    image.Config{ColorModel: cfg.ColorModel, Width: dstW, Height: dstH},
	}
	if gifColorTableLen(data[gifFlagsOffset]) > 0 {
		out.backgroundIndex = data[gifBackgroundOffset]
	}

	// Each of these is overwritten in full for every frame.
	var (
		scaled     = image.NewRGBA(dstRect)
		paletted   = image.NewPaletted(dstRect, palette.Plan9)
		scaler     = xdraw.CatmullRom.NewScaler(dstW, dstH, srcW, srcH)
		snapshot   *image.RGBA
		canvas     = image.NewRGBA(screen)
		compressed *gifFrame
		frame      image.Image
	)
	for {
		compressed, err = scanner.next()
		if errors.Is(err, io.EOF) {
			return out.finish(), nil
		}
		if err != nil {
			return nil, errors.Wrap(err, "decoding GIF")
		}

		if frame, err = compressed.decode(); err != nil {
			return nil, errors.Wrap(err, "decoding GIF")
		}

		if compressed.disposal == gif.DisposalPrevious {
			if snapshot == nil {
				snapshot = image.NewRGBA(screen)
			}
			draw.Draw(snapshot, screen, canvas, screen.Min, draw.Src)
		}

		draw.Draw(canvas, frame.Bounds(), frame, frame.Bounds().Min, draw.Over)

		scaler.Scale(scaled, dstRect, canvas, screen, xdraw.Src, nil)
		draw.FloydSteinberg.Draw(paletted, dstRect, scaled, image.Point{})

		if err = out.append(paletted, compressed.delay); err != nil {
			return nil, errors.Wrap(err, "encoding GIF")
		}

		switch compressed.disposal {
		case gif.DisposalBackground:
			// Clear the frame's region back to transparent for the next composite.
			draw.Draw(canvas, frame.Bounds(), image.Transparent, image.Point{}, draw.Src)
		case gif.DisposalPrevious:
			draw.Draw(canvas, screen, snapshot, screen.Min, draw.Src)
		}
	}
}

// gifWriter encodes a GIF one frame at a time. gif.EncodeAll wants every frame up front, so each is
// encoded as a GIF of its own and the pieces are joined.
type gifWriter struct {
	config          image.Config
	out             bytes.Buffer
	frame           bytes.Buffer
	loopCount       int
	animated        bool
	backgroundIndex byte
}

// append encodes a frame that covers the whole canvas.
func (w *gifWriter) append(frame *image.Paletted, delay int) error {
	w.frame.Reset()
	if err := gif.EncodeAll(&w.frame, &gif.GIF{
		Image:           []*image.Paletted{frame},
		Delay:           []int{delay},
		Disposal:        []byte{gif.DisposalNone},
		Config:          w.config,
		BackgroundIndex: w.backgroundIndex,
	}); err != nil {
		return err
	}

	encoded := w.frame.Bytes()
	headerLen, err := gifHeaderLen(encoded)
	if err != nil {
		return err
	}

	// Every frame's header is the same, so the first one serves for all of them.
	if w.out.Len() == 0 {
		w.out.Write(encoded[:headerLen])
		if w.animated && w.loopCount >= 0 {
			w.writeLoopCount()
		}
	}
	w.out.Write(encoded[headerLen : len(encoded)-1]) // less the trailer

	return nil
}

func (w *gifWriter) writeLoopCount() {
	w.out.Write([]byte{gifExtensionIntroducer, gifApplicationLabel, byte(len(gifLoopApplication))})
	w.out.WriteString(gifLoopApplication)

	block := []byte{3, 1, 0, 0, 0} // size, sub-block index, loop count (2 bytes), terminator
	binary.LittleEndian.PutUint16(block[2:4], uint16(w.loopCount))
	w.out.Write(block)
}

func (w *gifWriter) finish() []byte {
	w.out.WriteByte(gifTrailer)

	return w.out.Bytes()
}
