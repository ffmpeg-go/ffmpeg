// The filter hqx.
// Copyright (c) 2014 Clément Bœsch
//
// Permission to use, copy, modify, and/or distribute this software for any
// purpose with or without fee is hereby granted, provided that the above
// copyright notice and this permission notice appear in all copies.
//
// THE SOFTWARE IS PROVIDED "AS IS" AND THE AUTHOR DISCLAIMS ALL WARRANTIES
// WITH REGARD TO THIS SOFTWARE INCLUDING ALL IMPLIED WARRANTIES OF
// MERCHANTABILITY AND FITNESS. IN NO EVENT SHALL THE AUTHOR BE LIABLE FOR
// ANY SPECIAL, DIRECT, INDIRECT, OR CONSEQUENTIAL DAMAGES OR ANY DAMAGES
// WHATSOEVER RESULTING FROM LOSS OF USE, DATA OR PROFITS, WHETHER IN AN
// ACTION OF CONTRACT, NEGLIGENCE OR OTHER TORTIOUS ACTION, ARISING OUT OF
// OR IN CONNECTION WITH THE USE OR PERFORMANCE OF THIS SOFTWARE.

// Ported to Go from libavfilter/vf_hqx.c in FFmpeg 9.1.

package picture

import (
	"github.com/avsuite-go/ffmpeg/avfilter"
	"github.com/avsuite-go/ffmpeg/avutil"
	"github.com/avsuite-go/ffmpeg/internal/pixels"
)

func init() {
	avfilter.Register(&avfilter.Descriptor{
		Name: "hqx", Description: "Scale the input by 2, 3 or 4 using the hq*x magnification algorithm.", Options: []string{"n"},
		Inputs: avfilter.VideoPads, Outputs: avfilter.VideoPads,
		New: func(c *avfilter.Context, o *avutil.Options) (avfilter.Filter, error) {
			factor := o.Int("n", 3, 2, 4)
			return &enlarger{FormatFilter: pixels.NewFormatFilter(c, "bgra"), blockMaker: newHQX(factor), factor: factor, usesYUV: true}, nil
		},
	})
}

// hqx finds which of the eight adjacent pixels have a color that is different from the color of a pixel. This is the pattern of the
// pixel. The pattern selects how the filter mixes the colors. The filter does the same work for the four corners of the pixel. For
// each corner, it reads the adjacent pixels in a different order.
type hqx struct {
	factor  int
	corners [4]hqxCorner
	mixes   []hqxMixes // The index is hqxPattern.
}

// hqxCorner has the positions for one corner.
type hqxCorner struct {
	order    [9]uint8   // The positions of the pixel and its adjacent pixels. The first one is the pixel that touches the corner.
	patterns [256]uint8 // The patterns with their bits in the same order.
	outputs  [4]uint8   // The positions of the results in the square.
}

// hqxMix has the factors for the pixel, the pixel that touches its corner, the pixel above and the pixel on the left. The sum is 16.
type hqxMix struct{ center, corner, above, left uint32 }

// hqxMixes are the results for a corner. The factors 2, 3 and 4 use one, two and four results.
type hqxMixes [4]hqxMix

// These are the bits for the differences between pixels near a corner. The bits 0 to 7 are the pattern.
const (
	hqxAboveRight = 1 << (8 + iota) // The pixels above and on the right are different.
	hqxBelowLeft                    // The pixels below and on the left are different.
	hqxLeftAbove                    // The pixels on the left and above are different.
	hqxPatterns                     // The number of patterns.
)

// newHQX calculates the tables.
//
// Parameters:
//   - factor: the width of the square.
func newHQX(factor int) *hqx {
	h := &hqx{factor: factor, mixes: make([]hqxMixes, hqxPatterns)}
	orders := [4][9]uint8{{0, 1, 2, 3, 4, 5, 6, 7, 8}, {2, 1, 0, 5, 4, 3, 8, 7, 6}, {6, 7, 8, 3, 4, 5, 0, 1, 2}, {8, 7, 6, 5, 4, 3, 2, 1, 0}}
	outputs := [4][4]uint8{{0}, {1}, {2}, {3}}
	switch factor {
	case 3:
		// These corners are rotations. In the other cases, the corners are mirror images.
		orders[1], orders[2] = [9]uint8{2, 5, 8, 1, 4, 7, 0, 3, 6}, [9]uint8{6, 3, 0, 7, 4, 1, 8, 5, 2}
		outputs = [4][4]uint8{{0, 1}, {2, 5}, {6, 3}, {8, 7}}
	case 4:
		outputs = [4][4]uint8{{0, 1, 4, 5}, {3, 2, 7, 6}, {12, 13, 8, 9}, {15, 14, 11, 10}}
	}
	for i, order := range orders {
		c := &h.corners[i]
		c.order, c.outputs = order, outputs[i]
		for pattern := range c.patterns {
			for to, from := range withoutCenter(order) {
				c.patterns[pattern] |= uint8(pattern>>from&1) << to
			}
		}
	}
	for pattern := range h.mixes {
		h.mixes[pattern] = hqxRules[factor-2](hqxPattern(pattern))
	}
	return h
}

// withoutCenter returns the numbers of the bits in a pattern. A pattern has no bit for the pixel in the center.
//
// Parameters:
//   - order: refer to [hqxCorner].
func withoutCenter(order [9]uint8) (bits [8]uint8) {
	n := 0
	for _, position := range order {
		switch {
		case position < 4:
			bits[n] = position
		case position > 4:
			bits[n] = position - 1
		default:
			continue
		}
		n++
	}
	return bits
}

// makeBlocks implements blockMaker.
func (h *hqx) makeBlocks(dst [][]uint32, rows *nearRows) {
	for i := range len(rows.colors[nearReach]) - 2*nearReach {
		var colors, yuv [9]uint32
		for j := range 3 {
			copy(colors[3*j:], rows.colors[nearReach-1+j][i+nearReach-1:][:3])
		}
		if colors[4] == colors[1] && colors[4] == colors[3] && colors[4] == colors[5] && colors[4] == colors[7] &&
			colors[4] == colors[0] && colors[4] == colors[2] && colors[4] == colors[6] && colors[4] == colors[8] {
			fillBlock(dst, i, colors[4])
			continue
		}
		for j := range 3 {
			copy(yuv[3*j:], rows.yuv[nearReach-1+j][i+nearReach-1:][:3])
		}
		pattern := 0
		for j, bit := range [9]int{1, 2, 4, 8, 0, 16, 32, 64, 128} {
			if isDifferent(yuv[4], yuv[j]) {
				pattern |= bit
			}
		}
		var square [16]uint32
		square[4] = colors[4] // Only the factor 3 has a center.
		for j := range h.corners {
			c := &h.corners[j]
			near := func(position int) uint32 { return yuv[c.order[position]] }
			index := int(c.patterns[pattern])
			if isDifferent(near(1), near(5)) {
				index |= hqxAboveRight
			}
			if isDifferent(near(7), near(3)) {
				index |= hqxBelowLeft
			}
			if isDifferent(near(3), near(1)) {
				index |= hqxLeftAbove
			}
			mixes := &h.mixes[index]
			for k := range 1 << (h.factor - 2) {
				square[c.outputs[k]] = mixes[k].apply(colors[4], colors[c.order[0]], colors[c.order[1]], colors[c.order[3]])
			}
		}
		for j, row := range dst {
			copy(row[i*h.factor:][:h.factor], square[j*h.factor:])
		}
	}
}

// isDifferent tells if there is a large difference between two colors.
//
// Parameters:
//   - a, b: the results of [toYUV].
func isDifferent(a, b uint32) bool {
	return distance(int32(a>>16), int32(b>>16)) > 48 || distance(int32(a>>8&0xFF), int32(b>>8&0xFF)) > 7 || distance(int32(a&0xFF), int32(b&0xFF)) > 6
}

// apply mixes four colors.
//
// Parameters:
//   - center, corner, above, left: refer to [hqxMix].
func (m hqxMix) apply(center, corner, above, left uint32) uint32 {
	const mask = 0xFF00FF
	low := center&mask*m.center + corner&mask*m.corner + above&mask*m.above + left&mask*m.left
	high := center>>8&mask*m.center + corner>>8&mask*m.corner + above>>8&mask*m.above + left>>8&mask*m.left
	return low>>4&mask | high<<4&^mask
}

// These are the mixes of only two colors. The number is the factor of the second color.
var (
	hqxCenter  = hqxMix{center: 16}
	hqxLeft2   = hqxMix{center: 14, left: 2}
	hqxLeft4   = hqxMix{center: 12, left: 4}
	hqxLeft6   = hqxMix{center: 10, left: 6}
	hqxAbove2  = hqxMix{center: 14, above: 2}
	hqxAbove4  = hqxMix{center: 12, above: 4}
	hqxAbove6  = hqxMix{center: 10, above: 6}
	hqxCorner2 = hqxMix{center: 14, corner: 2}
	hqxCorner4 = hqxMix{center: 12, corner: 4}
	hqxCorner6 = hqxMix{center: 10, corner: 6}
)

// hqxPattern is a pattern together with the bits for the differences.
type hqxPattern int

// is tells if the pattern agrees with one of the conditions.
//
// Parameters:
//   - conditions: each number has a mask in the bits 8 to 15 and the necessary values of these bits in the bits 0 to 7.
func (p hqxPattern) is(conditions ...int) bool {
	for _, c := range conditions {
		if int(p)&(c>>8) == c&0xFF {
			return true
		}
	}
	return false
}

// differs is [hqxPattern.is], but a bit for a difference must also be set.
//
// Parameters:
//   - bit: the bit.
//   - conditions: refer to is.
func (p hqxPattern) differs(bit int, conditions ...int) bool {
	return int(p)&bit != 0 && p.is(conditions...)
}

// touchesCorner tells if the color of the corner continues into the pixel.
func (p hqxPattern) touchesCorner() bool {
	return p.differs(hqxLeftAbove, 0x6f2a, 0x5b0a, 0xbf3a, 0xdf5a, 0x9f8a, 0xcf8a, 0xef4e, 0x3f0e, 0xfb5a, 0xbb8a, 0x7f5a, 0xaf8a, 0xeb8a)
}

// These are conditions that more than one rule uses.
var (
	hqxFlat    = []int{0xbf37, 0xdb13} // The edge is almost horizontal.
	hqxSteep   = []int{0xdb49, 0xef6d} // The edge is almost vertical.
	hqxOnLeft  = []int{0x1b03, 0x4f43, 0x8b83, 0x6b43}
	hqxOnAbove = []int{0x4b09, 0x8b89, 0x1f19, 0x3b19}
	hqxRound   = []int{0x4f4b, 0x9f1b, 0x2f0b, 0xbe0a, 0xee0a, 0x7e0a, 0xeb4b, 0x3b1b}
	hqxLine    = []int{0x0b08, 0xf968, 0xf362, 0x6d6c, 0x6766, 0x3d3c, 0x3736, 0xf9f8, 0xdddc, 0xf3f2, 0xd7d6, 0xdd1c, 0xd716, 0x0b02}
)

// hqxRules are the rules for the factors 2, 3 and 4. For each result, the first rule that agrees with the pattern applies.
var hqxRules = [3]func(p hqxPattern) hqxMixes{hq2x, hq3x, hq4x}

// hq2x is the rule for the factor 2.
//
// Parameters:
//   - p: the pattern.
func hq2x(p hqxPattern) (m hqxMixes) {
	switch {
	case p.differs(hqxAboveRight, hqxFlat...):
		m[0] = hqxLeft4
	case p.differs(hqxBelowLeft, hqxSteep...):
		m[0] = hqxAbove4
	case p.differs(hqxLeftAbove, 0x0b0b, 0xfe4a, 0xfe1a):
		m[0] = hqxCenter
	case p.touchesCorner():
		m[0] = hqxCorner4
	case p.is(0x0b08):
		m[0] = hqxMix{center: 8, corner: 4, above: 4}
	case p.is(0x0b02):
		m[0] = hqxMix{center: 8, corner: 4, left: 4}
	case p.is(0x2f2f):
		m[0] = hqxMix{center: 14, left: 1, above: 1}
	case p.is(hqxFlat...):
		m[0] = hqxMix{center: 10, above: 4, left: 2}
	case p.is(hqxSteep...):
		m[0] = hqxMix{center: 10, left: 4, above: 2}
	case p.is(hqxOnLeft...):
		m[0] = hqxLeft4
	case p.is(hqxOnAbove...):
		m[0] = hqxAbove4
	case p.is(0x7e2a, 0xefab, 0xbf8f, 0x7e0e):
		m[0] = hqxMix{center: 4, left: 6, above: 6}
	case p.is(0xfb6a, 0x6f6e, 0x3f3e, 0xfbfa, 0xdfde, 0xdf1e):
		m[0] = hqxCorner4
	case p.is(0x0a00) || p.is(hqxRound...):
		m[0] = hqxMix{center: 8, left: 4, above: 4}
	default:
		m[0] = hqxMix{center: 12, left: 2, above: 2}
	}
	return m
}

// hq3x is the rule for the factor 3.
//
// Parameters:
//   - p: the pattern.
func hq3x(p hqxPattern) (m hqxMixes) {
	switch {
	case p.differs(hqxBelowLeft, hqxSteep...):
		m[0] = hqxAbove4
	case p.differs(hqxAboveRight, hqxFlat...):
		m[0] = hqxLeft4
	case p.differs(hqxLeftAbove, 0x0b0b, 0xfe4a, 0xfe1a):
		m[0] = hqxCenter
	case p.touchesCorner():
		m[0] = hqxCorner4
	case p.is(hqxOnAbove...):
		m[0] = hqxAbove4
	case p.is(hqxOnLeft...):
		m[0] = hqxLeft4
	case p.is(0x7e2a, 0xefab, 0xbf8f, 0x7e0e):
		m[0] = hqxMix{left: 8, above: 8}
	case p.is(hqxRound...):
		m[0] = hqxMix{center: 2, left: 7, above: 7}
	case p.is(hqxLine...):
		m[0] = hqxCorner4
	default:
		m[0] = hqxMix{center: 8, left: 4, above: 4}
	}
	switch {
	case p.differs(hqxAboveRight, 0xfede, 0x9e16, 0xda12, 0x1716, 0x5b12, 0xbb12), p.differs(hqxLeftAbove, 0x0f0b, 0x5e0a, 0xfb7b, 0x3b0b, 0xbe0a, 0x7a0a):
		m[1] = hqxCenter
	case p.is(0xbf8f, 0x7e0e, 0xbf37, 0xdb13):
		m[1] = hqxMix{above: 12, center: 4}
	case p.is(0x0200, 0x7c28, 0xeda9, 0xf5b4, 0xd990):
		m[1] = hqxAbove4
	case p.is(0x4f4b, 0xfb7b, 0xfe7e, 0x9f1b, 0x2f0b, 0xbe0a, 0x7e0a, 0xfb4b, 0xfbdb, 0xfede, 0xfe56, 0x5756, 0x9716, 0x3f1e, 0xdb12, 0xbb12):
		m[1] = hqxAbove2
	default:
		m[1] = hqxCenter
	}
	return m
}

// hq4x is the rule for the factor 4.
//
// Parameters:
//   - p: the pattern.
func hq4x(p hqxPattern) (m hqxMixes) {
	flatEdge, steepEdge, corner := p.differs(hqxAboveRight, hqxFlat...), p.differs(hqxBelowLeft, hqxSteep...), p.touchesCorner()
	flat, steep, onLeft, onAbove := p.is(hqxFlat...), p.is(hqxSteep...), p.is(hqxOnLeft...), p.is(hqxOnAbove...)
	round, line := p.is(hqxRound...), p.is(hqxLine...)
	alone := p.differs(hqxLeftAbove, 0x0f0b, 0x2b0b, 0xfe4a, 0xfe1a)
	moreLeft, moreAbove := p.is(0x7e2a, 0xefab), p.is(0xbf8f, 0x7e0e)

	switch {
	case flatEdge:
		m[0] = hqxLeft6
	case steepEdge:
		m[0] = hqxAbove6
	case p.differs(hqxLeftAbove, 0x0b0b, 0xfe4a, 0xfe1a):
		m[0] = hqxCenter
	case corner:
		m[0] = hqxCorner6
	case steep:
		m[0] = hqxLeft4
	case flat:
		m[0] = hqxAbove4
	case onLeft:
		m[0] = hqxLeft6
	case onAbove:
		m[0] = hqxAbove6
	case p.is(0x0f0b, 0x5e0a, 0x2b0b, 0xbe0a, 0x7a0a, 0xee0a):
		m[0] = hqxMix{left: 8, above: 8}
	case line:
		m[0] = hqxCorner6
	default:
		m[0] = hqxMix{center: 8, left: 4, above: 4}
	}
	switch {
	case flatEdge:
		m[1] = hqxLeft2
	case alone:
		m[1] = hqxCenter
	case corner:
		m[1] = hqxCorner4
	case p.is(0x2f2f):
		m[1] = hqxCenter
	case p.is(0x0a00):
		m[1] = hqxMix{center: 10, above: 4, left: 2}
	case p.is(0x0b08):
		m[1] = hqxMix{center: 10, above: 4, corner: 2}
	case p.is(0x0b09):
		m[1] = hqxAbove6
	case flat:
		m[1] = hqxMix{above: 12, center: 4}
	case moreLeft:
		m[1] = hqxMix{above: 8, center: 4, left: 4}
	case moreAbove:
		m[1] = hqxMix{above: 10, left: 6}
	case onLeft:
		m[1] = hqxLeft2
	case p.is(0xf362, 0x6766, 0x3736, 0xf3f2, 0xd7d6, 0xd716, 0x0b02):
		m[1] = hqxCorner4
	case round:
		m[1] = hqxMix{above: 8, center: 8}
	default:
		m[1] = hqxAbove4
	}
	switch {
	case steepEdge:
		m[2] = hqxAbove2
	case alone:
		m[2] = hqxCenter
	case corner:
		m[2] = hqxCorner4
	case p.is(0x2f2f):
		m[2] = hqxCenter
	case p.is(0x0a00):
		m[2] = hqxMix{center: 10, left: 4, above: 2}
	case p.is(0x0b02):
		m[2] = hqxMix{center: 10, left: 4, corner: 2}
	case p.is(0x0b03):
		m[2] = hqxLeft6
	case steep:
		m[2] = hqxMix{left: 12, center: 4}
	case moreAbove:
		m[2] = hqxMix{left: 8, center: 4, above: 4}
	case moreLeft:
		m[2] = hqxMix{left: 10, above: 6}
	case onAbove:
		m[2] = hqxAbove2
	case p.is(0x0b08, 0xf968, 0x6d6c, 0x3d3c, 0xf9f8, 0xdddc, 0xdd1c):
		m[2] = hqxCorner4
	case round:
		m[2] = hqxMix{left: 8, center: 8}
	default:
		m[2] = hqxLeft4
	}
	switch {
	case p.differs(hqxLeftAbove, 0x7f2b, 0xefab, 0xbf8f, 0x7f0f):
		m[3] = hqxCenter
	case corner:
		m[3] = hqxCorner2
	case p.is(0x0b03):
		m[3] = hqxLeft2
	case p.is(0x0b09):
		m[3] = hqxAbove2
	case p.is(0x0a00, 0x7e2a, 0xefab, 0xbf8f, 0x7e0e):
		m[3] = hqxMix{center: 12, left: 2, above: 2}
	case line:
		m[3] = hqxCorner2
	default:
		m[3] = hqxCenter
	}
	return m
}
