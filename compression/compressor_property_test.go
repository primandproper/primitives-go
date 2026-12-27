package compression_test

import (
	"bytes"
	"testing"

	"github.com/primandproper/primitives-go/v3/compression"

	"github.com/shoenig/test"
	"github.com/shoenig/test/must"
	"pgregory.net/rapid"
)

var algorithms = []compression.Algorithm{compression.AlgorithmZstd, compression.AlgorithmS2}

// forEachAlgorithm runs a property against every algorithm.
func forEachAlgorithm(t *testing.T, property func(*rapid.T, compression.Algorithm)) {
	t.Helper()

	for _, algorithm := range algorithms {
		t.Run(string(algorithm), func(t *testing.T) {
			t.Parallel()

			rapid.Check(t, func(rt *rapid.T) { property(rt, algorithm) })
		})
	}
}

// payloads generates inputs from empty to 512 KiB. The large ones repeat a
// chunk, so they reach past a compressor's block size without drawing every
// byte; the small ones are arbitrary, and mostly do not compress at all.
func payloads() *rapid.Generator[[]byte] {
	return rapid.Custom(func(t *rapid.T) []byte {
		chunk := rapid.SliceOfN(rapid.Byte(), 0, 512).Draw(t, "chunk")
		repeat := rapid.OneOf(rapid.Just(1), rapid.IntRange(1, 1024)).Draw(t, "repeat")

		return bytes.Repeat(chunk, repeat)
	})
}

func newCompressor(t *rapid.T, algorithm compression.Algorithm, limit uint64) *compression.StandardCompressor {
	compressor, err := compression.NewCompressor(algorithm, compression.WithMaxDecompressedBytes(limit))
	must.NoError(t, err)

	return compressor
}

func TestProperty_Compressor_RoundTrip(T *testing.T) {
	T.Parallel()

	forEachAlgorithm(T, func(t *rapid.T, algorithm compression.Algorithm) {
		payload := payloads().Draw(t, "payload")

		// Every limit that admits the payload, the exact one included. The lowest
		// is 1, because WithMaxDecompressedBytes reads 0 as the default.
		smallest := max(uint64(len(payload)), 1)
		limit := rapid.OneOf(
			rapid.Just(smallest),
			rapid.Uint64Range(smallest, smallest+2048),
			rapid.Uint64Range(smallest, 1<<63-2),
		).Draw(t, "limit")

		compressor := newCompressor(t, algorithm, limit)

		compressed, err := compressor.CompressBytes(payload)
		must.NoError(t, err)

		// bytes.Equal, because an empty payload may come back nil.
		decompressed, err := compressor.DecompressBytes(compressed)
		must.NoError(t, err)
		test.True(t, bytes.Equal(payload, decompressed), test.Sprintf("%d bytes came back as %d different ones", len(payload), len(decompressed)))
	})
}

func TestProperty_Compressor_OverLimitIsAnError(T *testing.T) {
	T.Parallel()

	forEachAlgorithm(T, func(t *rapid.T, algorithm compression.Algorithm) {
		chunk := rapid.SliceOfN(rapid.Byte(), 2, 512).Draw(t, "chunk")
		payload := bytes.Repeat(chunk, rapid.IntRange(1, 1024).Draw(t, "repeat"))

		largest := uint64(len(payload)) - 1
		limit := rapid.OneOf(rapid.Just(largest), rapid.Uint64Range(1, largest)).Draw(t, "limit")

		compressor := newCompressor(t, algorithm, limit)

		compressed, err := compressor.CompressBytes(payload)
		must.NoError(t, err)

		decompressed, err := compressor.DecompressBytes(compressed)
		test.ErrorIs(t, err, compression.ErrDecompressedTooLarge)
		test.Nil(t, decompressed)
	})
}

// TestProperty_Compressor_ArbitraryBytesNeverPanic draws noise, and also valid
// output with some bytes overwritten and the end cut off: noise rarely gets past
// a format's magic number.
func TestProperty_Compressor_ArbitraryBytesNeverPanic(T *testing.T) {
	T.Parallel()

	const limit = 1 << 20

	forEachAlgorithm(T, func(t *rapid.T, algorithm compression.Algorithm) {
		compressor := newCompressor(t, algorithm, limit)

		input := rapid.SliceOfN(rapid.Byte(), 0, 512).Draw(t, "noise")

		if rapid.Bool().Draw(t, "damaged") {
			compressed, err := compressor.CompressBytes(payloads().Draw(t, "payload"))
			must.NoError(t, err)

			// S2 writes nothing at all for an empty payload, leaving nothing to damage.
			for _, b := range input[:min(len(input), len(compressed), 8)] {
				compressed[rapid.IntRange(0, len(compressed)-1).Draw(t, "position")] = b
			}

			input = compressed[:rapid.IntRange(0, len(compressed)).Draw(t, "length")]
		}

		// Whether damaged input is an error is the format's to say. A panic fails
		// the property by itself, and output is bounded whatever the input claims.
		decompressed, err := compressor.DecompressBytes(input)
		if err != nil {
			test.Nil(t, decompressed)
		}

		test.LessEq(t, limit, len(decompressed))
	})
}
