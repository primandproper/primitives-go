package images

import (
	"bytes"
	"image"
	"image/color"
	"image/gif"
	"io"
	"testing"

	"github.com/primandproper/primitives-go/v3/errors"

	"github.com/shoenig/test"
	"github.com/shoenig/test/must"
	"pgregory.net/rapid"
)

// drawGIF draws an encoded GIF of up to four frames, each covering any part of a small canvas, with
// global or local color tables, transparency, and any delay, disposal and loop count.
func drawGIF(t *rapid.T) []byte {
	w, h := rapid.IntRange(1, 8).Draw(t, "w"), rapid.IntRange(1, 8).Draw(t, "h")
	drawPalette := func(name string) color.Palette {
		pal := color.Palette{color.RGBA{A: 255}, color.RGBA{R: 255, A: 255}, color.RGBA{G: 255, A: 255}}
		if rapid.Bool().Draw(t, name+" transparent") {
			pal[rapid.IntRange(0, 2).Draw(t, name+" index")] = color.RGBA{}
		}

		return pal
	}

	g := &gif.GIF{
		LoopCount: rapid.IntRange(-1, 65535).Draw(t, "loop"),
		Config:    image.Config{Width: w, Height: h},
	}
	if rapid.Bool().Draw(t, "global table") {
		g.Config.ColorModel = drawPalette("global")
	}

	for range rapid.IntRange(1, 4).Draw(t, "frames") {
		x0, y0 := rapid.IntRange(0, w-1).Draw(t, "x0"), rapid.IntRange(0, h-1).Draw(t, "y0")
		x1, y1 := rapid.IntRange(x0+1, w).Draw(t, "x1"), rapid.IntRange(y0+1, h).Draw(t, "y1")
		frame := image.NewPaletted(image.Rect(x0, y0, x1, y1), drawPalette("local"))
		for i := range frame.Pix {
			frame.Pix[i] = rapid.Uint8Range(0, 2).Draw(t, "pixel")
		}
		g.Image = append(g.Image, frame)
		g.Delay = append(g.Delay, rapid.IntRange(0, 65535).Draw(t, "delay"))
		g.Disposal = append(g.Disposal, rapid.Uint8Range(0, 3).Draw(t, "disposal"))
	}

	var b bytes.Buffer
	must.NoError(t, gif.EncodeAll(&b, g))

	return b.Bytes()
}

// TestProperty_GIFScanner_MatchesDecodeAll checks that scanning a GIF frame by frame yields what
// image/gif decodes all at once. Some of the GIFs are then damaged: whatever image/gif still
// accepts must scan the same, or a crafted file could hide frames from the limits.
func TestProperty_GIFScanner_MatchesDecodeAll(T *testing.T) {
	T.Parallel()

	rapid.Check(T, func(t *rapid.T) {
		data := drawGIF(t)
		for range rapid.IntRange(0, 2).Draw(t, "damaged bytes") {
			// Past the dimensions, so that a damaged GIF stays small.
			data[rapid.IntRange(gifFlagsOffset, len(data)-1).Draw(t, "at")] = rapid.Byte().Draw(t, "byte")
		}

		want, wantErr := gif.DecodeAll(bytes.NewReader(data))
		frames, loopCount, err := scanGIF(data)
		if wantErr != nil {
			return // only the pixels may be damaged, which scanning does not look at.
		}
		must.NoError(t, err)
		must.EqOp(t, len(want.Image), frames)
		test.EqOp(t, want.LoopCount, loopCount)

		s, err := newGIFScanner(data)
		must.NoError(t, err)
		for i := range want.Image {
			frame, nextErr := s.next()
			must.NoError(t, nextErr)
			test.EqOp(t, want.Delay[i], frame.delay)
			test.EqOp(t, want.Disposal[i], frame.disposal)

			got, decodeErr := frame.decode()
			must.NoError(t, decodeErr)
			test.Eq(t, image.Image(want.Image[i]), got)
		}
		_, err = s.next()
		test.True(t, errors.Is(err, io.EOF))
	})
}
