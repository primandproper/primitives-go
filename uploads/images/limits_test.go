package images

import (
	"bytes"
	"image"
	"image/color"
	"image/gif"
	"image/png"
	"runtime"
	"runtime/metrics"
	"testing"

	"github.com/primandproper/primitives-go/v3/errors"

	"github.com/shoenig/test"
	"github.com/shoenig/test/must"
)

// buildRepeatedGIF builds a GIF of identical w x h frames, holding only one of them uncompressed.
func buildRepeatedGIF(t *testing.T, frames, w, h int) []byte {
	t.Helper()

	one := buildAnimatedGIF(t, 1, w, h)
	headerLen, err := gifHeaderLen(one)
	must.NoError(t, err)

	block := one[headerLen : len(one)-1]
	out := append(bytes.Clone(one[:headerLen]), bytes.Repeat(block, frames)...)

	return append(out, gifTrailer)
}

// allocatedBytes reports how much fn allocates. Only a test that never calls t.Parallel may use it:
// the count is process-wide, and parallel tests do not start until the serial ones are done.
func allocatedBytes(fn func()) uint64 {
	var before, after runtime.MemStats
	runtime.ReadMemStats(&before)
	fn()
	runtime.ReadMemStats(&after)

	return after.TotalAlloc - before.TotalAlloc
}

// peakLiveBytes reports how much more memory was reachable while fn ran than before it, by
// collecting garbage continuously. The same restriction applies.
func peakLiveBytes(fn func()) uint64 {
	live := func() uint64 {
		runtime.GC()
		s := []metrics.Sample{{Name: "/gc/heap/live:bytes"}}
		metrics.Read(s)

		return s[0].Value.Uint64()
	}

	before := live()
	done := make(chan struct{})
	go func() {
		defer close(done)
		fn()
	}()

	peak := before
	for {
		select {
		case <-done:
			return peak - before
		default:
			peak = max(peak, live())
		}
	}
}

//nolint:paralleltest // measures process-wide allocation.
func TestDecode_rejectsGIFBombCheaply(t *testing.T) {
	const w, h = 2000, 2000
	data := buildRepeatedGIF(t, 60, w, h)

	var err error
	allocated := allocatedBytes(func() { _, err = Decode(bytes.NewReader(data)) })
	test.ErrorIs(t, err, ErrImageTooLarge)
	// One decoded frame alone would be a byte per pixel.
	test.Less(t, uint64(w*h), allocated)

	img := &Image{ContentType: imageGIF, Data: data}
	allocated = allocatedBytes(func() { _, err = img.Thumbnail(100, 100) })
	test.ErrorIs(t, err, ErrImageTooLarge)
	test.Less(t, uint64(w*h), allocated)
}

//nolint:paralleltest // measures the process-wide heap.
func TestImage_Thumbnail_holdsOneFrameAtATime(t *testing.T) {
	const frames, w, h = 40, 400, 400
	img := &Image{ContentType: imageGIF, Data: buildRepeatedGIF(t, frames, w, h)}

	var err error
	peak := peakLiveBytes(func() { _, err = img.Thumbnail(20, 20) })
	must.NoError(t, err)
	t.Logf("peak of %d bytes", peak)
	// The canvas and scaling buffers take about 1 MB. Holding every frame would take 6.4 MB.
	test.Less(t, uint64(frames*w*h/2), peak)
}

func TestDecode_limits(T *testing.T) {
	T.Parallel()

	var still bytes.Buffer
	must.NoError(T, png.Encode(&still, image.NewGray(image.Rect(0, 0, 40, 20))))
	animated := buildAnimatedGIF(T, 3, 40, 20)

	for name, tc := range map[string]struct {
		tooLow  Option
		allowed Option
		data    []byte
	}{
		"pixels of a still image": {data: still.Bytes(), tooLow: WithMaxPixels(799), allowed: WithMaxPixels(800)},
		"pixels of a GIF canvas":  {data: animated, tooLow: WithMaxPixels(799), allowed: WithMaxPixels(800)},
		"frames":                  {data: animated, tooLow: WithMaxFrames(2), allowed: WithMaxFrames(3)},
		"pixels across frames":    {data: animated, tooLow: WithMaxTotalPixels(2399), allowed: WithMaxTotalPixels(2400)},
	} {
		T.Run(name, func(t *testing.T) {
			t.Parallel()

			img, err := Decode(bytes.NewReader(tc.data), tc.tooLow)
			test.ErrorIs(t, err, ErrImageTooLarge)
			test.Nil(t, img)

			_, err = Decode(bytes.NewReader(tc.data), tc.allowed)
			test.NoError(t, err)

			// The last option wins, and a nil one is ignored.
			_, err = Decode(bytes.NewReader(tc.data), tc.tooLow, nil, tc.allowed)
			test.NoError(t, err)
		})
	}

	T.Run("total pixels do not apply to a single frame", func(t *testing.T) {
		t.Parallel()

		_, err := Decode(bytes.NewReader(still.Bytes()), WithMaxTotalPixels(1))
		test.NoError(t, err)
		_, err = Decode(bytes.NewReader(buildAnimatedGIF(t, 1, 40, 20)), WithMaxTotalPixels(1))
		test.NoError(t, err)
	})

	T.Run("default pixels", func(t *testing.T) {
		t.Parallel()

		_, err := Decode(bytes.NewReader(buildPNGHeaderWithDimensions(t, 10000, 5001)))
		test.ErrorIs(t, err, ErrImageTooLarge)

		// At the limit the header passes, and decoding fails for want of any pixels.
		_, err = Decode(bytes.NewReader(buildPNGHeaderWithDimensions(t, 10000, 5000)))
		test.Error(t, err)
		test.False(t, errors.Is(err, ErrImageTooLarge))
	})

	T.Run("default frames", func(t *testing.T) {
		t.Parallel()

		_, err := Decode(bytes.NewReader(buildRepeatedGIF(t, DefaultMaxFrames, 4, 4)))
		test.NoError(t, err)
		_, err = Decode(bytes.NewReader(buildRepeatedGIF(t, DefaultMaxFrames+1, 4, 4)))
		test.ErrorIs(t, err, ErrImageTooLarge)
	})
}

func TestImage_Thumbnail_limits(T *testing.T) {
	T.Parallel()

	T.Run("applies the defaults to an image built by hand", func(t *testing.T) {
		t.Parallel()

		i := &Image{ContentType: imagePNG, Data: buildPNGHeaderWithDimensions(t, 10000, 5001)}
		_, err := i.Thumbnail(10, 10)
		test.ErrorIs(t, err, ErrImageTooLarge)

		i = &Image{ContentType: imageGIF, Data: buildRepeatedGIF(t, DefaultMaxFrames+1, 4, 4)}
		_, err = i.Thumbnail(10, 10)
		test.ErrorIs(t, err, ErrImageTooLarge)
	})

	T.Run("keeps the limits the image was decoded with", func(t *testing.T) {
		t.Parallel()

		data := buildRepeatedGIF(t, DefaultMaxFrames+1, 4, 4)
		img, err := Decode(bytes.NewReader(data), WithMaxFrames(DefaultMaxFrames+1))
		must.NoError(t, err)

		thumb, err := img.Thumbnail(2, 2)
		must.NoError(t, err)

		// A thumbnail keeps every frame, so it needs the raised limit too.
		_, err = thumb.Thumbnail(1, 1)
		test.NoError(t, err)
	})
}

func TestGIFThumbnail_compositing(T *testing.T) {
	T.Parallel()

	red, blue := color.RGBA{R: 255, A: 255}, color.RGBA{B: 255, A: 255}
	pal := color.Palette{color.RGBA{}, red, blue}
	fill := func(r image.Rectangle, index uint8) *image.Paletted {
		p := image.NewPaletted(r, pal)
		for i := range p.Pix {
			p.Pix[i] = index
		}

		return p
	}
	canvas, corner := image.Rect(0, 0, 8, 8), image.Rect(0, 0, 4, 4)

	for name, tc := range map[string]struct {
		want     color.RGBA
		disposal byte
	}{
		"none keeps the frame":              {disposal: gif.DisposalNone, want: blue},
		"previous restores what it covered": {disposal: gif.DisposalPrevious, want: red},
		"background clears its region":      {disposal: gif.DisposalBackground, want: color.RGBA{}},
	} {
		T.Run(name, func(t *testing.T) {
			t.Parallel()

			// A red canvas, then a blue corner with the disposal under test, then a frame that
			// touches only the opposite corner and so shows what the disposal left behind.
			var b bytes.Buffer
			must.NoError(t, gif.EncodeAll(&b, &gif.GIF{
				Image:    []*image.Paletted{fill(canvas, 1), fill(corner, 2), fill(image.Rect(7, 7, 8, 8), 1)},
				Delay:    []int{5, 10, 15},
				Disposal: []byte{gif.DisposalNone, tc.disposal, gif.DisposalNone},
				Config:   image.Config{Width: 8, Height: 8},
			}))

			thumb, err := (&Image{ContentType: imageGIF, Data: b.Bytes()}).Thumbnail(8, 8)
			must.NoError(t, err)
			got, err := gif.DecodeAll(bytes.NewReader(thumb.Data))
			must.NoError(t, err)

			test.Eq(t, []int{5, 10, 15}, got.Delay)
			must.SliceLen(t, 3, got.Image)

			// The output palette has no transparent entry, so a cleared region comes out black.
			want := tc.want
			want.A = 255
			test.Eq(t, color.Color(want), got.Image[2].At(1, 1))
			test.Eq(t, color.Color(red), got.Image[2].At(6, 1))
		})
	}

	T.Run("20 frames of 400x400", func(t *testing.T) {
		t.Parallel()

		img, err := Decode(bytes.NewReader(buildAnimatedGIF(t, 20, 400, 400)))
		must.NoError(t, err)
		thumb, err := img.Thumbnail(100, 100)
		must.NoError(t, err)

		got, err := gif.DecodeAll(bytes.NewReader(thumb.Data))
		must.NoError(t, err)
		test.SliceLen(t, 20, got.Image)
		test.EqOp(t, 3, got.LoopCount)
		test.EqOp(t, 100, got.Config.Width)
	})
}
