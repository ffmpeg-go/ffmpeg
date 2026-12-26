// dav1d, sequence header
// Copyright © 2018-2020, VideoLAN and dav1d authors
// Copyright © 2018, Two Orioles, LLC
// Copyright © 2018-2021, VideoLAN and dav1d authors
// Copyright © 2018, VideoLAN and dav1d authors
// The file COPYING has the licence.

// Ported to Go from include/dav1d/headers.h, src/obu.c and src/getbits.c in dav1d 1.6.0.

package dav1d

import (
	"errors"
	"math/bits"

	"github.com/avsuite-go/ffmpeg/internal/bitio"
)

var (
	errTruncated = errors.New("the data of the AV1 unit are too short")
	errSequence  = errors.New("the AV1 sequence header is incorrect")
	errFrame     = errors.New("the AV1 frame header is incorrect")
	errUnit      = errors.New("the AV1 unit is incorrect")
)

const (
	maxSegments  = 8
	maxTilesSide = 64 // The largest number of tiles in a row or in a column.
	references   = 7  // The number of references of a frame.
	storedFrames = 8  // The number of frames that the decoder keeps.

	noPrimary = 7 // The value of frameHeader.primary for a frame that does not use the state of a different frame.
)

// featureMode tells if a feature is on. The value can be different for each frame.
type featureMode uint8

const (
	featureOff featureMode = iota
	featureOn
	featureAdaptive
)

// decide returns the value of the feature for a frame.
//
// Parameters:
//   - r: contains the value if it can be different for each frame.
func (m featureMode) decide(r *headerReader) bool {
	if m == featureAdaptive {
		return r.Flag()
	}
	return m == featureOn
}

// sequenceHeader has the properties of all frames in a sequence.
type sequenceHeader struct {
	profile                int
	stillPicture, reduced  bool // A reduced header has fewer elements. It is for one picture.
	hasTiming, equalTimes  bool
	tick, scale, ticks     uint32
	hasModel               bool // The sequence has data for a model of the decoder.
	delayBits              int
	modelTick              uint32
	removalBits            int
	presentationBits       int
	hasDisplayModel        bool
	points                 int
	operatingPoints        [32]operatingPoint
	widthBits, heightBits  int
	width, height          int // The largest size of a frame.
	hasFrameNumbers        bool
	numberDistanceBits     int
	numberBits             int
	largeSquares           bool // A superblock has 128x128 samples. If not, it has 64x64 samples.
	filterMode             bool // The mode modeFilter is possible.
	filterEdges            bool // The decoder can filter the adjacent samples before the prediction.
	interIntra             bool
	masks                  bool // A mix of two predictions can use a mask.
	warpedMotion           bool
	twoFilters             bool // The filters for the two directions can be different.
	hasOrder               bool
	weightedMix            bool // The weights of a mix can depend on the distance of the references.
	storedVectors          bool // A frame can use the vectors of its references.
	screenTools            featureMode
	integerVectors         featureMode
	orderBits              int
	superResolution        bool
	directionalFilter      bool
	restoration            bool
	depth                  int
	monochrome             bool
	hasColor               bool
	primaries, transfer    int
	matrix                 int
	fullRange              bool
	smallX, smallY         bool // The planes for chroma have half of the samples in this direction.
	position               int  // The position of the chroma samples.
	separateChromaQuantity bool // The quantizers of the two planes for chroma can be different.
	grain                  bool
}

// operatingPoint selects layers of the stream.
type operatingPoint struct {
	layers       int
	level, minor int
	tier         bool
	hasDelays    bool
	delay        int
	delays       operatingDelays
}

// operatingDelays has the times for the model of the decoder. They can change in a sequence.
type operatingDelays struct {
	decoder, encoder uint32
	lowDelay         bool
}

// headerReader reads the elements of the headers. The reader gives zeros after the end of the data.
type headerReader struct{ bitio.Reader }

// newHeaderReader makes a reader.
//
// Parameters:
//   - data: the bytes of the headers.
func newHeaderReader(data []byte) *headerReader { return &headerReader{bitio.NewReader(data)} }

// isShort tells if the reader is after the end of the data.
func (r *headerReader) isShort() bool { return r.Left() < 0 }

// bits reads a number.
//
// Parameters:
//   - n: the number of bits. It is not more than 31.
func (r *headerReader) bits(n int) int { return int(r.Bits(n)) }

// signedIfSet reads a flag and then a number with a sign. It returns zero if the flag is not set.
//
// Parameters:
//   - n: the number of bits in the number.
func (r *headerReader) signedIfSet(n int) int {
	if !r.Flag() {
		return 0
	}
	return int(r.Signed(n))
}

// uniform reads a number for which all values have almost the same probability.
//
// Parameters:
//   - n: the number of the possible values.
func (r *headerReader) uniform(n int) int {
	if n <= 1 {
		return 0
	}
	length := log2(n) + 1
	short := 1<<uint(length) - n
	v := r.bits(length - 1)
	if v < short {
		return v
	}
	return v<<1 - short + r.bits(1)
}

// variable reads a number that has a variable number of bits. The result is false if the number is too large.
func (r *headerReader) variable() (v uint32, ok bool) {
	n := 0
	for !r.Flag() {
		if n++; n == 32 {
			return 0, false
		}
	}
	return uint32(1<<uint(n)-1) + r.Bits(n), true
}

// near reads a number with a sign that is probably near a reference.
//
// Parameters:
//   - reference: the reference.
//   - n: the number of bits for the absolute value.
func (r *headerReader) near(reference, n int) int {
	start := 1 << uint(n)
	reference += start
	last := 2 << uint(n)
	v := 0
	for i := 0; ; i++ {
		b := 3 + max(i-1, 0)
		if last < v+3<<uint(b) {
			v += r.uniform(last - v + 1)
			break
		}
		if !r.Flag() {
			v += r.bits(b)
			break
		}
		v += 1 << uint(b)
	}
	if reference*2 <= last {
		return unfold(reference, v) - start
	}
	return last - unfold(last-reference, v) - start
}

// readSequence reads a sequence header.
//
// Parameters:
//   - r: the reader.
func readSequence(r *headerReader) (*sequenceHeader, error) {
	s := &sequenceHeader{profile: r.bits(3), stillPicture: r.Flag(), reduced: r.Flag()}
	if s.profile > 2 || s.reduced && !s.stillPicture {
		return nil, errSequence
	}
	if s.reduced {
		s.points = 1
		s.operatingPoints[0] = operatingPoint{level: 2 + r.bits(3), minor: r.bits(2), delay: 10}
	} else if !s.readPoints(r) {
		return nil, errSequence
	}
	s.widthBits, s.heightBits = r.bits(4)+1, r.bits(4)+1
	s.width, s.height = r.bits(s.widthBits)+1, r.bits(s.heightBits)+1
	if !s.reduced {
		if s.hasFrameNumbers = r.Flag(); s.hasFrameNumbers {
			s.numberDistanceBits = r.bits(4) + 2
			s.numberBits = r.bits(3) + s.numberDistanceBits + 1
		}
	}
	s.largeSquares, s.filterMode, s.filterEdges = r.Flag(), r.Flag(), r.Flag()
	if s.reduced {
		s.screenTools, s.integerVectors = featureAdaptive, featureAdaptive
	} else {
		s.readTools(r)
	}
	s.superResolution, s.directionalFilter, s.restoration = r.Flag(), r.Flag(), r.Flag()
	if !s.readColor(r) {
		return nil, errSequence
	}
	s.grain = r.Flag()
	r.Flag() // The last bit.
	if r.isShort() {
		return nil, errTruncated
	}
	return s, nil
}

// readPoints reads the times and the operating points. The result is false if the data are incorrect.
//
// Parameters:
//   - r: the reader.
func (s *sequenceHeader) readPoints(r *headerReader) bool {
	if s.hasTiming = r.Flag(); s.hasTiming {
		s.tick, s.scale = r.Bits(32), r.Bits(32)
		if s.equalTimes = r.Flag(); s.equalTimes {
			ticks, ok := r.variable()
			if !ok {
				return false
			}
			s.ticks = ticks + 1
		}
		if s.hasModel = r.Flag(); s.hasModel {
			s.delayBits = r.bits(5) + 1
			s.modelTick = r.Bits(32)
			s.removalBits, s.presentationBits = r.bits(5)+1, r.bits(5)+1
		}
	}
	s.hasDisplayModel = r.Flag()
	s.points = r.bits(5) + 1
	for i := range s.points {
		p := &s.operatingPoints[i]
		p.layers = r.bits(12)
		if p.layers != 0 && (p.layers&0xff == 0 || p.layers&0xf00 == 0) {
			return false
		}
		p.level, p.minor = 2+r.bits(3), r.bits(2)
		p.tier = p.level > 3 && r.Flag()
		if s.hasModel {
			if p.hasDelays = r.Flag(); p.hasDelays {
				p.delays = operatingDelays{r.Bits(s.delayBits), r.Bits(s.delayBits), r.Flag()}
			}
		}
		p.delay = 10
		if s.hasDisplayModel && r.Flag() {
			p.delay = r.bits(4) + 1
		}
	}
	return true
}

// readTools reads the tools that are available for a sequence of frames.
//
// Parameters:
//   - r: the reader.
func (s *sequenceHeader) readTools(r *headerReader) {
	s.interIntra, s.masks, s.warpedMotion, s.twoFilters = r.Flag(), r.Flag(), r.Flag(), r.Flag()
	if s.hasOrder = r.Flag(); s.hasOrder {
		s.weightedMix, s.storedVectors = r.Flag(), r.Flag()
	}
	mode := func() featureMode {
		if r.Flag() {
			return featureAdaptive
		}
		return featureMode(r.bits(1))
	}
	s.screenTools, s.integerVectors = mode(), featureAdaptive
	if s.screenTools != featureOff {
		s.integerVectors = mode()
	}
	if s.hasOrder {
		s.orderBits = r.bits(3) + 1
	}
}

// The codes of the color properties for RGB samples.
const (
	primariesBT709 = 1
	transferSRGB   = 13
	matrixRGB      = 0
	codeUnknown    = 2
)

// readColor reads the format of the samples. The result is false if the data are incorrect.
//
// Parameters:
//   - r: the reader.
func (s *sequenceHeader) readColor(r *headerReader) bool {
	s.depth = 8 + 2*r.bits(1)
	if s.profile == 2 && s.depth > 8 {
		s.depth += 2 * r.bits(1)
	}
	s.monochrome = s.profile != 1 && r.Flag()
	s.primaries, s.transfer, s.matrix = codeUnknown, codeUnknown, codeUnknown
	if s.hasColor = r.Flag(); s.hasColor {
		s.primaries, s.transfer, s.matrix = r.bits(8), r.bits(8), r.bits(8)
	}
	switch {
	case s.monochrome:
		s.fullRange = r.Flag()
		s.smallX, s.smallY = true, true
		return true // There are no elements for chroma.
	case s.primaries == primariesBT709 && s.transfer == transferSRGB && s.matrix == matrixRGB:
		s.fullRange = true
		if s.profile != 1 && (s.profile != 2 || s.depth != 12) {
			return false
		}
	default:
		s.fullRange = r.Flag()
		switch {
		case s.profile == 0:
			s.smallX, s.smallY = true, true
		case s.profile == 2 && s.depth == 12:
			s.smallX = r.Flag()
			s.smallY = s.smallX && r.Flag()
		case s.profile == 2:
			s.smallX = true
		}
		if s.smallX && s.smallY {
			s.position = r.bits(2)
		}
	}
	s.separateChromaQuantity = r.Flag()
	return true
}

// isSameSequence tells if two headers are for the same sequence. Only the times for the model of the decoder can be different.
//
// Parameters:
//   - t: the other header.
func (s *sequenceHeader) isSameSequence(t *sequenceHeader) bool {
	a, b := *s, *t
	for i := range a.operatingPoints {
		a.operatingPoints[i].delays, b.operatingPoints[i].delays = operatingDelays{}, operatingDelays{}
	}
	return a == b
}

// distance returns the difference of two positions in the display order.
//
// Parameters:
//   - a, b: the positions.
func (s *sequenceHeader) distance(a, b int) int {
	if s.orderBits == 0 {
		return 0
	}
	sign := 1 << uint(s.orderBits-1)
	d := a - b
	return d&(sign-1) - d&sign
}

// lastLayer returns the number of the highest spatial layer.
//
// Parameters:
//   - layers: the layers of the operating point.
func lastLayer(layers int) int { return max(bits.Len(uint(layers>>8))-1, 0) }
