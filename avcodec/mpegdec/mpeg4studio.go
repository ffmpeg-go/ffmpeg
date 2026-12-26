// The profile of MPEG-4 part 2 for studios
// Copyright (c) 2000, 2001 Fabrice Bellard
// Copyright (c) 2002-2010 Michael Niedermayer <michaelni@gmx.at>
// Copyright (c) 2018 Kieran Kunhya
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

// Ported to Go from libavcodec/mpeg4videodec.c in FFmpeg 9.1.

package mpegdec

import (
	"math/bits"
	"sync"
	"unsafe"

	"github.com/avsuite-go/ffmpeg/avcodec/blocks"
	"github.com/avsuite-go/ffmpeg/avcodec/mpeg4video"
	"github.com/avsuite-go/ffmpeg/avcodec/mpegtables"
	"github.com/avsuite-go/ffmpeg/internal/bitio"
)

// studioDepth is the number of bits of a sample.
const studioDepth = 10

// studio has the data of a macroblock in the profile for studios. All its pictures are I-pictures.
type studio struct {
	blocks  [12][64]int32 // The coefficients. The blocks of the two chroma planes come alternately.
	samples [3][256]uint16
	mode    studioMode
	planes  [3][]uint16
	strides [3]int
}

// studioMode tells what a macroblock has.
type studioMode int

const (
	studioTransform studioMode = iota // The coefficients of a transform.
	studioForward                     // The differences between the samples.
	studioBackward                    // The same, from the last sample to the first one.
)

// studioVLC has the codes of the profile for studios.
type studioVLC struct {
	means  [2]*bitio.VLC // The sizes of the mean values, for the luma and the chroma.
	groups [12]*bitio.VLC
}

// studioCodes returns the codes.
var studioCodes = sync.OnceValue(func() *studioVLC {
	v := &studioVLC{means: [2]*bitio.VLC{
		bitio.MustVLC(firstBits, mpegtables.ListLengths(mpegtables.StudioLumaMeans[:])),
		bitio.MustVLC(firstBits, mpegtables.ListLengths(mpegtables.StudioChromaMeans[:])),
	}}
	for i := range v.groups {
		v.groups[i] = bitio.MustVLC(firstBits, mpegtables.ListLengths(mpegtables.StudioGroups[i][:]))
	}
	return v
})

// studioGroups has, for each group of coefficients, the number of additional bits, and the table for the next group.
var studioGroups = [22]struct{ size, next uint8 }{
	{0, 0}, {0, 1}, {1, 1}, {2, 1}, {3, 1}, {4, 1}, {5, 1}, {1, 2}, {2, 2}, {3, 2}, {4, 2}, {5, 2}, {6, 2}, {1, 3}, {2, 4}, {3, 5},
	{4, 6}, {5, 7}, {6, 8}, {7, 9}, {8, 10}, {0, 11},
}

// decodeStudio decodes the slices of a picture.
func (d *mpeg4) decodeStudio() {
	if d.studio == nil {
		d.studio = new(studio)
	}
	s := d.studio
	for i := range s.planes {
		p := &d.current.planes[i]
		s.planes[i], s.strides[i] = unsafe.Slice((*uint16)(unsafe.Pointer(&p.Pix[0])), len(p.Pix)/2), p.Stride/2
	}
	d.x, d.y = 0, 0
	r := &d.r
	for d.y < d.mbHeight {
		d.decodeStudioSlice()
		if d.y >= d.mbHeight {
			return
		}
		for r.Align(); r.Left() >= 32 && r.Peek(32) != mpeg4video.CodeSlice; {
			r.Skip(8)
		}
		if r.Left() < 32 {
			return
		}
	}
}

// decodeStudioSlice decodes a slice. It stops at the first error.
func (d *mpeg4) decodeStudioSlice() {
	r := &d.r
	if r.Left() < 32 || r.Bits(32) != mpeg4video.CodeSlice {
		return
	}
	count := d.mbWidth * d.mbHeight
	first := int(r.Bits(bits.Len(uint(count))))
	if first >= count {
		return
	}
	d.x, d.y = first%d.mbWidth, first/d.mbWidth
	d.readStudioQuantizer()
	if r.Flag() {
		r.Skip(1 + 1 + 6) // The number of the picture and two flags.
		for r.Flag() {
			r.Skip(8)
		}
	}
	h := &d.headers
	mean := 1 << (studioDepth + h.LevelPrecision + h.MeanPrecision - 1)
	d.lastMean = [3]int{mean, mean, mean}
	for ; d.y < d.mbHeight; d.y++ {
		for ; d.x < d.mbWidth; d.x++ {
			if !d.readStudioMacroblock() {
				return
			}
			d.writeStudioMacroblock()
			left := r.Left()
			if isEnd := left >= 24 && r.Peek(23) == 0 || left < 8 && r.Peek(8) == 0; isEnd {
				if d.x++; d.x == d.mbWidth {
					d.x, d.y = 0, d.y+1
				}
				return
			}
		}
		d.x = 0
	}
}

// readStudioQuantizer reads a quantizer.
func (d *mpeg4) readStudioQuantizer() {
	if d.quantizer = int(d.r.Bits(5)); d.headers.IsNonlinear {
		d.quantizer = mpegtables.NonlinearScales[d.quantizer]
	} else {
		d.quantizer *= 2
	}
}

// readStudioMacroblock reads a macroblock. The result is false if it is damaged.
func (d *mpeg4) readStudioMacroblock() bool {
	r, s := &d.r, d.studio
	if !r.Flag() {
		r.Skip(1)
		if s.mode = studioForward; r.Flag() {
			s.mode = studioBackward
		}
		for i := range s.samples {
			if !d.readStudioSamples(i) {
				return false
			}
		}
		return true
	}
	s.mode = studioTransform
	if !r.Flag() {
		r.Skip(1)
		d.readStudioQuantizer()
	}
	for n := range d.studioBlocks() {
		if !d.readStudioBlock(&s.blocks[n], n) {
			return false
		}
	}
	return true
}

// chromaShift returns 1 if the chroma has half the width of the luma, and else 0.
func (d *mpeg4) chromaShift() int { return d.Stream.PixelFormat.Descriptor().ChromaShiftX }

// studioBlocks returns the number of blocks in a macroblock.
func (d *mpeg4) studioBlocks() int { return 12 - 4*d.chromaShift() }

// readStudioBlock reads the coefficients of a block. The result is false if it is damaged.
//
// Parameters:
//   - b: gets the coefficients.
//   - n: the number of the block.
func (d *mpeg4) readStudioBlock(b *[64]int32, n int) bool {
	const limit = 1 << (studioDepth + 6)
	r, h, codes := &d.r, &d.headers, studioCodes()
	plane, means, matrix := 0, codes.means[0], &h.Intra
	if n >= 4 {
		plane, matrix = n&1+1, &h.ChromaIntra
		if !h.IsRGB {
			means = codes.means[1]
		}
	}
	clear(b[:])
	size := int(r.VLC(means))
	if size < 0 {
		return false
	}
	if size > 0 {
		d.lastMean[plane] += mpeg4video.ReadDifference(r, size)
		if size > 8 && !r.Flag() {
			return false
		}
	}
	mean := d.lastMean[plane] * (8 >> h.MeanPrecision)
	if !h.HasMatrices {
		mean *= 8 >> h.LevelPrecision
	}
	b[0] = int32(min(max(mean, -limit), limit-1))
	odd := 1 ^ b[0] // The lowest bit is 1 if the sum of the coefficients is even.

	table := codes.groups[0]
	for at := 1; ; {
		group := int(r.VLC(table))
		if group < 0 {
			return false
		}
		size := int(studioGroups[group].size)
		table = codes.groups[studioGroups[group].next]
		level := 0
		switch {
		case group == 0:
			b[63] ^= odd & 1
			return true
		case group <= 6:
			at += 1<<size + int(r.Bits(size))
			continue
		case group <= 12:
			run := int(r.Bits(size - 1))
			at += 1<<(size-1) + run
			if level = -1; r.Flag() {
				level = 1
			}
		case group <= 20:
			if at > 63 {
				return false
			}
			level = mpeg4video.ReadDifference(r, size)
		default:
			level = int(r.Signed(studioDepth + h.LevelPrecision + 4))
		}
		if at > 63 {
			return false
		}
		position := mpegtables.ZigzagOrder[at]
		if h.AlternateScan {
			position = mpegtables.AlternateOrder[at]
		}
		at++
		level = int(int32(level*int(matrix[position])*d.quantizer<<(3-h.LevelPrecision))) / 16
		b[position] = int32(min(max(level, -limit), limit-1))
		odd ^= b[position]
	}
}

// readStudioSamples reads the samples of a macroblock without a transform. The result is false if they are damaged.
//
// Parameters:
//   - plane: the number of the plane.
func (d *mpeg4) readStudioSamples(plane int) bool {
	const middle, mask, escape = 1 << (studioDepth - 1), 1<<studioDepth - 1, 11
	r, width := &d.r, 16
	if plane > 0 {
		width >>= d.chromaShift()
	}
	mean, size := int(r.Bits(studioDepth)), int(r.Bits(4))
	d.lastMean[plane] = mean << (d.headers.LevelPrecision + d.headers.MeanPrecision)
	if size == 15 {
		size = 0
	} else if size == 0 || size > 11 {
		return false
	}
	if mean == 0 {
		return false
	}
	samples := d.studio.samples[plane][:]
	for y := range 16 {
		left, above := middle, middle
		for x := range width {
			corner := above
			prefix := 0
			for prefix < escape+1 && !r.Flag() {
				prefix++
			}
			var difference int
			switch prefix {
			case escape:
				difference = int(r.Bits(studioDepth))
			case escape + 1:
				return false
			default:
				difference = prefix<<size + int(r.Bits(size))
			}
			if difference&1 != 0 {
				difference = -difference >> 1
			} else {
				difference >>= 1
			}
			if y > 0 {
				above = int(samples[(y-1)*width+x])
			}
			low, high := min(left, above), max(left, above)
			prediction := min(max(left+above-corner, low), high)
			other := (min(low, corner) + max(high, corner)) >> 1
			if other == prediction {
				other = mean
			}
			if other > prediction {
				difference = -difference
			}
			left = (difference + prediction) & mask
			samples[y*width+x] = uint16(left)
		}
	}
	return true
}

// writeStudioMacroblock writes the samples of a macroblock.
func (d *mpeg4) writeStudioMacroblock() {
	s := d.studio
	if s.mode != studioTransform {
		for i := range s.planes {
			d.writeStudioSamples(i)
		}
		return
	}
	for n := range d.studioBlocks() {
		plane, x, y, width := 0, n&1, n>>1, 16
		if n >= 4 {
			plane, x, y, width = n&1+1, (n-4)>>2, n>>1&1, 16>>d.chromaShift()
		}
		at := (16*d.y+8*y)*s.strides[plane] + width*d.x + 8*x
		blocks.StudioTransform.WriteWide(s.planes[plane][at:], s.strides[plane], &s.blocks[n])
	}
}

// writeStudioSamples writes the samples of one plane that did not have a transform.
//
// Parameters:
//   - plane: the number of the plane.
func (d *mpeg4) writeStudioSamples(plane int) {
	s, width := d.studio, 16
	if plane > 0 {
		width >>= d.chromaShift()
	}
	dst, stride, samples := s.planes[plane][16*d.y*s.strides[plane]+width*d.x:], s.strides[plane], s.samples[plane][:16*width]
	for y := range 16 {
		row, src := dst[y*stride:][:width], samples[y*width:][:width]
		if s.mode == studioForward {
			copy(row, src)
			continue
		}
		src = samples[(15-y)*width:][:width]
		for x := range row {
			row[x] = src[width-1-x]
		}
	}
}
