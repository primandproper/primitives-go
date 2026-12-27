package images

import (
	"bytes"
	"encoding/binary"
	"image"
	"image/gif"
	"io"

	"github.com/primandproper/primitives-go/v3/errors"
)

const (
	// gifFixedHeaderLen is the length of a GIF's signature and logical screen descriptor.
	gifFixedHeaderLen = 13
	// gifFlagsOffset is where the logical screen descriptor keeps its color table flags.
	gifFlagsOffset = 10
	// gifBackgroundOffset is where the logical screen descriptor keeps its background color index.
	gifBackgroundOffset = 11
	// gifImageDescriptorLen is the length of an image descriptor, less its introducer.
	gifImageDescriptorLen = 9

	gifExtensionIntroducer = 0x21
	gifImageIntroducer     = 0x2C
	gifTrailer             = 0x3B

	gifPlainTextLabel      = 0x01
	gifGraphicControlLabel = 0xF9
	gifCommentLabel        = 0xFE
	gifApplicationLabel    = 0xFF

	gifLoopApplication = "NETSCAPE2.0"

	// gifNoLoop is the gif.GIF.LoopCount of a GIF that declares no loop count.
	gifNoLoop = -1
)

var errMalformedGIF = errors.New("malformed GIF")

// gifFrame is one frame of a GIF, still compressed.
type gifFrame struct {
	// header is the GIF's own header, including its global color table.
	header []byte
	// block is everything from the end of the previous frame to the end of this one.
	block    []byte
	delay    int
	disposal byte
}

// decode decompresses the frame. image/gif can only decode every frame at once or just the first,
// so this hands it a GIF whose first frame is this one.
func (f *gifFrame) decode() (image.Image, error) {
	return gif.Decode(io.MultiReader(bytes.NewReader(f.header), bytes.NewReader(f.block)))
}

// gifScanner walks a GIF's blocks and yields its frames without decompressing them. It splits
// blocks exactly as image/gif does, including where that departs from the specification, so the
// two cannot disagree about how many frames a GIF has.
type gifScanner struct {
	data   []byte
	header []byte
	pos    int
	// loopCount follows gif.GIF.LoopCount. It is final only once next has returned io.EOF.
	loopCount int
	delay     int
	// disposal outlives the frame it was set for, as it does in image/gif.
	disposal byte
}

func newGIFScanner(data []byte) (*gifScanner, error) {
	n, err := gifHeaderLen(data)
	if err != nil {
		return nil, err
	}

	return &gifScanner{data: data, header: data[:n], pos: n, loopCount: gifNoLoop}, nil
}

// scanGIF counts a GIF's frames and reads its loop count. Given a malformed GIF, it returns the
// number of frames before the damage along with the error.
func scanGIF(data []byte) (frames, loopCount int, err error) {
	s, err := newGIFScanner(data)
	if err != nil {
		return 0, gifNoLoop, err
	}

	for {
		if _, err = s.next(); err != nil {
			if errors.Is(err, io.EOF) {
				err = nil
			}

			return frames, s.loopCount, err
		}
		frames++
	}
}

// gifHeaderLen returns the length of a GIF's header, including its global color table.
func gifHeaderLen(data []byte) (int, error) {
	if len(data) < gifFixedHeaderLen {
		return 0, errors.Wrap(errMalformedGIF, "truncated header")
	}

	n := gifFixedHeaderLen + gifColorTableLen(data[gifFlagsOffset])
	if len(data) < n {
		return 0, errors.Wrap(errMalformedGIF, "truncated color table")
	}

	return n, nil
}

// gifColorTableLen returns the length of the color table that a flags byte declares.
func gifColorTableLen(flags byte) int {
	if flags&0x80 == 0 {
		return 0
	}

	return 3 << (1 + flags&0x07)
}

// next returns the next frame, or io.EOF at the GIF's trailer.
func (s *gifScanner) next() (*gifFrame, error) {
	start := s.pos

	for {
		introducer, err := s.take(1)
		if err != nil {
			return nil, err
		}

		switch introducer[0] {
		case gifExtensionIntroducer:
			if err = s.extension(); err != nil {
				return nil, err
			}
		case gifImageIntroducer:
			if err = s.image(); err != nil {
				return nil, err
			}

			frame := &gifFrame{header: s.header, block: s.data[start:s.pos], delay: s.delay, disposal: s.disposal}
			s.delay = 0

			return frame, nil
		case gifTrailer:
			return nil, io.EOF
		default:
			return nil, errors.Wrapf(errMalformedGIF, "unknown block type 0x%.2x", introducer[0])
		}
	}
}

// take consumes the next n bytes.
func (s *gifScanner) take(n int) ([]byte, error) {
	if len(s.data)-s.pos < n {
		return nil, errors.Wrap(errMalformedGIF, "truncated")
	}

	b := s.data[s.pos : s.pos+n]
	s.pos += n

	return b, nil
}

// subBlock consumes one length-prefixed sub-block. An empty one terminates a sequence.
func (s *gifScanner) subBlock() ([]byte, error) {
	size, err := s.take(1)
	if err != nil {
		return nil, err
	}

	return s.take(int(size[0]))
}

// skipSubBlocks consumes sub-blocks up to and including the terminator.
func (s *gifScanner) skipSubBlocks() error {
	for {
		block, err := s.subBlock()
		if err != nil {
			return err
		}
		if len(block) == 0 {
			return nil
		}
	}
}

// image consumes an image descriptor, its color table and its compressed pixels.
func (s *gifScanner) image() error {
	descriptor, err := s.take(gifImageDescriptorLen)
	if err != nil {
		return err
	}

	// The color table is followed by one byte giving the LZW code size.
	if _, err = s.take(gifColorTableLen(descriptor[gifImageDescriptorLen-1]) + 1); err != nil {
		return err
	}

	return s.skipSubBlocks()
}

func (s *gifScanner) extension() error {
	label, err := s.take(1)
	if err != nil {
		return err
	}

	switch label[0] {
	case gifGraphicControlLabel:
		return s.graphicControl()
	case gifCommentLabel:
		return s.skipSubBlocks()
	case gifPlainTextLabel:
		// A size byte, which image/gif does not read, and the 12 bytes it always announces.
		if _, err = s.take(13); err != nil {
			return err
		}

		return s.skipSubBlocks()
	case gifApplicationLabel:
		return s.application()
	default:
		return errors.Wrapf(errMalformedGIF, "unknown extension 0x%.2x", label[0])
	}
}

// graphicControl reads the delay and disposal of the frame that follows.
func (s *gifScanner) graphicControl() error {
	// Size, flags, delay (2 bytes), transparent color index, terminator.
	b, err := s.take(6)
	if err != nil {
		return err
	}
	if b[0] != 4 || b[5] != 0 {
		return errors.Wrap(errMalformedGIF, "invalid graphic control extension")
	}

	s.disposal = b[1] >> 2 & 0x07
	s.delay = int(binary.LittleEndian.Uint16(b[2:4]))

	return nil
}

// application consumes an application extension, reading the loop count if it is the one that
// carries it.
func (s *gifScanner) application() error {
	name, err := s.subBlock()
	if err != nil {
		return err
	}

	if string(name) == gifLoopApplication {
		var block []byte
		if block, err = s.subBlock(); err != nil {
			return err
		}
		if len(block) == 0 {
			return nil
		}
		if len(block) == 3 && block[0] == 1 {
			s.loopCount = int(binary.LittleEndian.Uint16(block[1:3]))
		}
	}

	return s.skipSubBlocks()
}
