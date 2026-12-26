// conversions that move components
// Copyright (C) 2001-2012 Michael Niedermayer <michaelni@gmx.at>
//
// This file is part of ffmpeg-go.
//
// ffmpeg-go is free software; you can redistribute it and/or
// modify it under the terms of the GNU Lesser General Public
// License as published by the Free Software Foundation; either
// version 2.1 of the License, or (at your option) any later version.
//
// ffmpeg-go is distributed in the hope that it will be useful,
// but WITHOUT ANY WARRANTY; without even the implied warranty of
// MERCHANTABILITY or FITNESS FOR A PARTICULAR PURPOSE.  See the GNU
// Lesser General Public License for more details.

// Ported to Go from libswscale/swscale_unscaled.c and libswscale/rgb2rgb.c in FFmpeg 9.1.

package swscale

import (
	"encoding/binary"
	"strings"

	"github.com/avsuite-go/ffmpeg/avutil"
)

// move is the conversion of one component of the output.
type move struct {
	from, to       layout
	srcShift       int    // The base-2 logarithm of the number of output rows that share a source row.
	shiftX, shiftY int    // The subsampling of the output component.
	constant       bool   // The source has no such component. All samples have the same value.
	value          uint16 // The value for constant.
	left, right    int    // The sample is v<<left | v>>right.
	direct         bool   // The two components have the same words, or words that differ only in their order.
	repeats        bool   // For a row with an odd width, the pixel after the end gets the value of the last pixel.
}

// noBits is a shift that removes all bits of a sample.
const noBits = 31

// mover changes the position of components, their number of bits and their order of bytes.
type mover struct {
	moves  []move
	merges bool // Some components share a byte.
	align  int
}

// newMover makes a step that gives each component of the output the values of the same component of the source.
// If the source has no alpha, the output is opaque. More bits get a copy of the high bits.
//
// Parameters:
//   - src, dst: the formats.
func newMover(src, dst format) *mover {
	m := &mover{align: 1 << dst.ChromaShiftY}
	count := dst.Components
	if count == 3 && !dst.isPlanar() && dst.Component[3].Depth > 0 {
		count = 4 // The format has unused bits. FFmpeg sets them.
	}
	for i := range count {
		c := move{to: dst.layoutOf(i), right: noBits}
		c.shiftX, c.shiftY = dst.planeShifts(i)
		c.repeats = i == 0 && dst.isPacked() && dst.ChromaShiftX > 0
		to := dst.Component[i].Depth
		m.merges = m.merges || !dst.isPlanar() && dst.Component[i].Shift != 0
		if i >= src.Components || i >= dst.Components && src.Component[i].Depth != to {
			c.constant, c.value = true, uint16(1<<to-1)
			m.moves = append(m.moves, c)
			continue
		}
		from := src.Component[i].Depth
		c.from = src.layoutOf(i)
		_, shift := src.planeShifts(i)
		c.srcShift = shift - c.shiftY
		c.left = to - from
		if from < to {
			c.right = 2*from - to
		}
		if from == 5 && to == 6 {
			c.right = noBits // FFmpeg does not copy the high bit in this one conversion.
		}
		c.direct = from == to && c.from.bytes == c.to.bytes && from == 8*c.from.bytes
		m.moves = append(m.moves, c)
	}
	return m
}

func (m *mover) start(*picture) {}
func (m *mover) alignment() int { return m.align }
func (m *mover) serial() bool   { return false }

func (m *mover) run(_ int, dst, src *picture, y, height int) {
	buffer := make([]uint16, dst.width)
	if m.merges {
		size := dst.width * m.moves[0].to.step
		for line := y; line < y+height; line++ {
			clear(dst.row(0, line)[:size])
		}
	}
	for i := range m.moves {
		c := &m.moves[i]
		width := ceilShift(dst.width, c.shiftX)
		values := buffer[:width]
		if c.constant {
			for x := range values {
				values[x] = c.value
			}
		}
		for line := y >> c.shiftY; line < ceilShift(y+height, c.shiftY); line++ {
			out := dst.row(c.to.plane, line)
			switch {
			case c.constant:
			case c.direct:
				copyWords(out[c.to.offset:], src.row(c.from.plane, line>>c.srcShift)[c.from.offset:], c.to.step, c.from.step,
					c.to.bytes, width, c.from.big != c.to.big)
			default:
				load(values, src.row(c.from.plane, line>>c.srcShift), c.from)
				changeDepth(values, c.left, c.right)
			}
			if !c.direct {
				merge(out, values, c.to, m.merges)
			}
			if c.repeats && width&1 != 0 {
				at := c.to.offset + width*c.to.step
				copy(out[at:at+c.to.bytes], out[at-c.to.step:])
			}
		}
	}
}

// changeDepth changes the number of bits.
//
// Parameters:
//   - values: the values.
//   - left: the number of bits to add. It is negative if the number of bits becomes smaller.
//   - right: the shift that gives the low bits from the high bits.
func changeDepth(values []uint16, left, right int) {
	if left < 0 {
		for i, v := range values {
			values[i] = v >> -left
		}
	} else if left > 0 {
		for i, v := range values {
			values[i] = v<<left | v>>right
		}
	}
}

// copyWords copies one component.
//
// Parameters:
//   - dst, src: the memory from the first word of the component.
//   - dstStep, srcStep: the distance between the pixels.
//   - size: the number of bytes in a word.
//   - width: the number of words.
//   - swap: true to change the order of the bytes.
func copyWords(dst, src []byte, dstStep, srcStep, size, width int, swap bool) {
	switch {
	case swap && dstStep == size && srcStep == size:
		swapWords(dst, src, size, width)
	case swap:
		for i := range width {
			for b := range size {
				dst[i*dstStep+b] = src[i*srcStep+size-1-b]
			}
		}
	case dstStep == size && srcStep == size:
		copy(dst[:width*size], src)
	default:
		for b := range size {
			dst, src := dst[b:], src[b:]
			for i := range width {
				dst[i*dstStep] = src[i*srcStep]
			}
		}
	}
}

// swapWords copies words and changes the order of their bytes.
//
// Parameters:
//   - dst, src: the memory.
//   - size: the number of bytes in a word, 2 or 4.
//   - count: the number of words.
func swapWords(dst, src []byte, size, count int) {
	dst, src = dst[:count*size], src[:count*size]
	if size == 4 {
		for i := 0; i+4 <= len(dst); i += 4 {
			binary.LittleEndian.PutUint32(dst[i:], binary.BigEndian.Uint32(src[i:]))
		}
		return
	}
	for i := 0; i+2 <= len(dst); i += 2 {
		binary.LittleEndian.PutUint16(dst[i:], binary.BigEndian.Uint16(src[i:]))
	}
}

// merge writes one component and does not change its limits.
//
// Parameters:
//   - dst: the row.
//   - values: the values.
//   - l: the position of the component.
//   - keep: true to keep the bits of the other components.
func merge(dst []byte, values []uint16, l layout, keep bool) {
	dst = dst[l.offset:]
	switch {
	case l.bytes == 1 && keep:
		for i, v := range values {
			dst[i*l.step] |= byte(v << l.shift)
		}
	case l.bytes == 1:
		for i, v := range values {
			dst[i*l.step] = byte(v << l.shift)
		}
	default:
		for i, v := range values {
			at := dst[i*l.step:]
			v <<= l.shift
			if keep {
				v |= word(at, l.big)
			}
			putWord(at, v, l.big)
		}
	}
}

// pairs is a list of sources and outputs.
type pairs map[[2]avutil.PixelFormat]bool

// newPairs makes a list. Each group has the names of sources, the character ">" and the names of outputs. The
// character ";" is between the groups.
//
// Parameters:
//   - groups: the groups.
func newPairs(groups string) pairs {
	p := pairs{}
	for group := range strings.SplitSeq(groups, ";") {
		from, to, _ := strings.Cut(group, ">")
		for src := range formatSet(from) {
			for dst := range formatSet(to) {
				p[[2]avutil.PixelFormat{src, dst}] = true
			}
		}
	}
	return p
}

// has tells if the list contains a conversion.
//
// Parameters:
//   - src, dst: the formats.
func (p pairs) has(src, dst format) bool {
	return p[[2]avutil.PixelFormat{src.PixelFormat, dst.PixelFormat}]
}

var (
	rgba32    = formatSet("argb rgba bgra abgr")
	rgb48     = formatSet("rgb48+ bgr48+")
	rgba64    = formatSet("rgba64+ bgra64+")
	x2rgb     = formatSet("x2rgb10le x2bgr10le")
	byteRGB   = formatSet("argb rgba bgra abgr rgb24 bgr24")
	planar16  = formatSet("gbrp9+ gbrp10+ gbrp12+ gbrp14+ gbrp16+ gbrap10+ gbrap12+ gbrap14+ gbrap16+")
	planar16X = formatSet(`gbrp10+ gbrp12+ gbrp14+ gbrp16+ gbrap10+ gbrap12+ gbrap14+ gbrap16+ gbrp10msb+ gbrp12msb+`)

	// movedPairs has the conversions that only move components.
	movedPairs = newPairs(`yuv420p yuva420p > nv12 nv21; yuv444p yuva444p > nv24 nv42; nv12 nv21 > yuv420p;
		nv24 nv42 > yuv444p; yuv422p > yuyv422 uyvy422; yuyv422 uyvy422 > yuv422p;
		gbrp > gbrap; gbrp10le > gbrap10le; gbrp12le > gbrap12le; gbrp14le > gbrap14le; gbrp16le > gbrap16le;
		gbrap > gbrp; gbrap10le > gbrp10le; gbrap12le > gbrp12le; gbrap14le > gbrp14le; gbrap16le > gbrp16le;
		ayuv > vuya vuyx uyva; vuya > ayuv uyva; uyva > ayuv vuya vuyx`)
	// quickPairs has the conversions that FFmpeg uses only if speed is more important than quality.
	quickPairs = newPairs("yuv420p yuva420p > yuyv422 uyvy422")
	// highPairs has the conversions to words that keep the value in the high bits.
	highPairs = newPairs(`yuv420p yuva420p yuv420p10le yuva420p10le yuv420p12le yuv420p14le yuv420p16le yuva420p16le >
		p010le p016le`)
)

// movesRGB tells if FFmpeg converts from one RGB format to another one without YUV between them.
//
// Parameters:
//   - src, dst: the formats.
//   - flags: the flags of the conversion.
func movesRGB(src, dst format, flags Flags) bool {
	from, to := src.PixelFormat, dst.PixelFormat
	switch {
	case byteRGB[from]:
		if to == avutil.PixelFormatGBRP || to == avutil.PixelFormatGBRAP {
			return true
		}
	case from == avutil.PixelFormatGBRP || from == avutil.PixelFormatGBRAP:
		return byteRGB[to]
	case planar16[from] && (rgb48[to] || rgba64[to]), planar16X[from] && x2rgb[to]:
		return true
	case (rgb48[from] || rgba64[from]) && planar16[to], x2rgb[from] && planar16X[to]:
		return true
	case rgb48[from] && rgb48[to]:
		return src.isRGBInt() != dst.isRGBInt()
	case rgb48[from] && rgba64[to], rgba64[from] && rgb48[to], x2rgb[from] && (rgb48[to] || rgba64[to]):
		return true
	}
	if rgba32[from] && rgba32[to] {
		return true
	}
	if !(src.isRGBInt() || src.isBGRInt()) || !(dst.isRGBInt() || dst.isBGRInt()) {
		return false
	}
	if flags&BitExact != 0 && (to == avutil.PixelFormatBGRA || to == avutil.PixelFormatRGBA) {
		return false
	}
	srcBits, dstBits, opposite := src.BitsPerPixel(), dst.BitsPerPixel(), src.isRGBInt() != dst.isRGBInt()
	if dstBits < 24 && dstBits < srcBits && flags&(FastBilinear|Point) == 0 {
		return false // The conversion needs a dither.
	}
	usual := func(bits int) bool { return bits == 15 || bits == 16 || bits == 24 || bits == 32 }
	if srcBits == 12 {
		return opposite && dstBits == 12 || !opposite && dstBits == 15
	}
	return usual(srcBits) && usual(dstBits) && (srcBits != dstBits || opposite && srcBits != 32)
}

// moverFor makes a [mover] if the conversion only moves components. If not, it returns nil.
//
// Parameters:
//   - src, dst: the formats.
//   - flags: the flags of the conversion.
func moverFor(src, dst format, flags Flags) step {
	quick := flags&(FastBilinear|Point) != 0 && quickPairs.has(src, dst)
	high := highPairs.has(src, dst)
	if !quick && !high && !movedPairs.has(src, dst) && !movesRGB(src, dst, flags) {
		return nil
	}
	m := newMover(src, dst)
	if high {
		// The low bits of the source stay in the output, although the format has no meaning for them.
		m.merges = false
		for i := range m.moves {
			c := &m.moves[i]
			c.left, c.right, c.direct = 16-src.depth(), noBits, false
			c.to.shift = 0
		}
	}
	return m
}
