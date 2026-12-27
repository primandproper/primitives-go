package images

import (
	"bytes"
	"image/gif"
	"slices"
	"testing"

	"github.com/shoenig/test"
	"github.com/shoenig/test/must"
)

func Test_scanGIF(T *testing.T) {
	T.Parallel()

	T.Run("steps over extensions between frames as image/gif does", func(t *testing.T) {
		t.Parallel()

		whole := buildAnimatedGIF(t, 2, 4, 4)
		body := whole[:len(whole)-1]

		for name, extension := range map[string][]byte{
			"comment":     {0x21, 0xFE, 2, 0x2C, 0x3B, 0},
			"plain text":  append([]byte{0x21, 0x01, 12}, append(make([]byte, 12), 1, 'x', 0)...),
			"application": append([]byte{0x21, 0xFF, 11}, append([]byte("SOMETHINGXY"), 1, 0x2C, 0)...),
			// image/gif takes a plain text header to be 12 bytes whatever size it declares.
			"plain text with a false size": append([]byte{0x21, 0x01, 0}, append(make([]byte, 12), 0)...),
			"loop count after the frames":  append([]byte{0x21, 0xFF, 11}, append([]byte(gifLoopApplication), 3, 1, 9, 0, 0)...),
		} {
			data := append(slices.Concat(body, extension), gifTrailer)

			want, err := gif.DecodeAll(bytes.NewReader(data))
			must.NoError(t, err, must.Sprint(name))
			frames, loopCount, err := scanGIF(data)
			must.NoError(t, err, must.Sprint(name))
			test.EqOp(t, len(want.Image), frames, test.Sprint(name))
			test.EqOp(t, want.LoopCount, loopCount, test.Sprint(name))
		}
	})

	T.Run("every truncation is an error", func(t *testing.T) {
		t.Parallel()

		data := buildAnimatedGIF(t, 2, 4, 4)
		for n := range data {
			_, _, err := scanGIF(data[:n])
			test.ErrorIs(t, err, errMalformedGIF)
		}
	})

	T.Run("counts the frames before the damage", func(t *testing.T) {
		t.Parallel()

		data := buildAnimatedGIF(t, 3, 4, 4)
		data[len(data)-1] = 0x00

		frames, _, err := scanGIF(data)
		test.ErrorIs(t, err, errMalformedGIF)
		test.EqOp(t, 3, frames)
	})

	T.Run("unknown extension", func(t *testing.T) {
		t.Parallel()

		data := buildAnimatedGIF(t, 1, 4, 4)
		_, _, err := scanGIF(append(data[:len(data)-1], 0x21, 0x42, 0))
		test.ErrorIs(t, err, errMalformedGIF)
	})

	T.Run("invalid graphic control", func(t *testing.T) {
		t.Parallel()

		data := buildAnimatedGIF(t, 1, 4, 4)
		_, _, err := scanGIF(append(data[:len(data)-1], 0x21, 0xF9, 5, 0, 0, 0, 0, 0))
		test.ErrorIs(t, err, errMalformedGIF)
	})
}
