// Prediction without motion of RealVideo 6
// Copyright (c) 2007 Mike Melanson, Konstantin Shishkov
// Copyright (C) 2023 Peter Ross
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

// Ported to Go from libavcodec/rv60dec.c and libavcodec/rv60data.h in FFmpeg 9.1.

package rv60

import (
	"math/bits"

	"github.com/avsuite-go/ffmpeg/internal/pixels"
)

// These are the prediction modes without a direction. The other modes are directions: from 2 to 17 the main direction is horizontal,
// and from 18 to 34 it is vertical.
const (
	modePlane      = 0
	modeMean       = 1
	modeHorizontal = 10
	modeVertical   = 26
	modeCount      = 35
)

// These lists have the slope of a direction, and the inverse of the slope. The index is the distance from modeVertical.
var (
	slopes        = [9]int{0, 2, 5, 9, 13, 17, 21, 26, 32}
	inverseSlopes = [9]int{0, 4096, 1638, 910, 630, 482, 390, 315, 256}
)

// middle is the value of the pixels outside of the picture.
const middle = 0x80

// side has the pixels at one side of a block. The first one is in the corner. The pixels for the block come next, and then the same
// number of pixels after its end.
type side struct {
	pixels      [2*unitSize + 1]byte
	isAvailable bool
}

// load reads the pixels.
//
// Parameters:
//   - pix: the pixels of the plane.
//   - corner: the position of the corner.
//   - step: the distance between two pixels.
//   - size: the size of the block.
//   - isAvailable: the side is inside the picture.
//   - hasCorner: the corner is also inside.
//   - isLong: the pixels after the end of the block are available. Otherwise, the function repeats the last pixel.
func (s *side) load(pix []byte, corner, step, size int, isAvailable, hasCorner, isLong bool) {
	if s.isAvailable = isAvailable; !isAvailable {
		for i := range s.pixels {
			s.pixels[i] = middle
		}
		return
	}
	if s.pixels[0] = middle; hasCorner {
		s.pixels[0] = pix[corner]
	}
	count := size
	if isLong {
		count *= 2
	}
	for i := 1; i <= count; i++ {
		s.pixels[i] = pix[corner+i*step]
	}
	for i := count + 1; i <= 2*size; i++ {
		s.pixels[i] = s.pixels[count]
	}
}

// soften copies pixels with a weak filter. The first pixel and the last one do not change.
//
// Parameters:
//   - dst: gets the pixels.
//   - src: the pixels. The two lists have the same length.
func soften(dst, src []byte) {
	last := len(dst) - 1
	dst[0], dst[last] = src[0], src[last]
	for i := 1; i < last; i++ {
		dst[i] = byte((int(src[i-1]) + 2*int(src[i]) + int(src[i+1]) + 2) >> 2)
	}
}

// ramp makes a linear change in 32 steps.
//
// Parameters:
//   - dst: gets the pixels.
//   - from, to: the first pixel, and the pixel after the last step.
func ramp(dst []byte, from, to byte) {
	sum, step := int(from)<<5+16, int(to)-int(from)
	for i := range dst {
		dst[i] = byte(sum >> 5)
		sum += step
	}
}

// predictor predicts blocks from the adjacent pixels.
type predictor struct {
	top, left side
}

// predict predicts a square block.
//
// Parameters:
//   - dst: gets the pixels.
//   - stride: the distance between two rows.
//   - size: the number of rows.
//   - mode: the prediction mode, which is correct.
//   - isLuma: the block is a part of the luma. The filter for the first row and column is only for these blocks.
func (p *predictor) predict(dst []byte, stride, size, mode int, isLuma bool) {
	switch {
	case mode == modePlane:
		p.predictPlane(dst, stride, size)
	case mode == modeMean:
		p.predictMean(dst, stride, size, isLuma)
	case mode < 18:
		// The horizontal directions are the same as the vertical ones, but rows and columns are exchanged.
		predictDirection(dst, 1, stride, size, 2*18-mode, &p.left, &p.top, isLuma)
	default:
		predictDirection(dst, stride, 1, size, mode, &p.top, &p.left, isLuma)
	}
}

// predictPlane makes a gradient between the pixels above, the pixels to the left and those after their ends.
//
// Parameters:
//   - dst, stride, size: refer to [predictor.predict].
func (p *predictor) predictPlane(dst []byte, stride, size int) {
	var columns, steps [unitSize]int32
	shift := bits.TrailingZeros(uint(size))
	top, left := p.top.pixels[1:], p.left.pixels[1:]
	for x := range size {
		columns[x], steps[x] = int32(top[x])<<shift, int32(left[size])-int32(top[x])
	}
	for y := range size {
		step := int32(top[size]) - int32(left[y])
		sum := int32(left[y])<<shift + int32(size)
		row := dst[y*stride:][:size]
		for x := range row {
			columns[x] += steps[x]
			sum += step
			row[x] = byte((sum + columns[x]) >> (shift + 1))
		}
	}
}

// predictMean fills the block with the mean of the adjacent pixels.
//
// Parameters:
//   - dst, stride, size, isLuma: refer to [predictor.predict].
func (p *predictor) predictMean(dst []byte, stride, size int, isLuma bool) {
	sum, count := 0, 0
	for _, s := range []*side{&p.top, &p.left} {
		if s.isAvailable {
			for _, v := range s.pixels[1:][:size] {
				sum += int(v)
			}
			count += size
		}
	}
	mean := middle
	if count > 0 {
		mean = (sum + count/2) / count
	}
	for y := range size {
		row := dst[y*stride:][:size]
		for x := range row {
			row[x] = byte(mean)
		}
	}
	if !isLuma || count != 2*size {
		return
	}
	top, left := p.top.pixels[1:], p.left.pixels[1:]
	dst[0] = byte((int(top[0]) + int(left[0]) + 2*mean + 2) >> 2)
	for i := 1; i < size; i++ {
		dst[i] = byte((int(top[i]) + 3*mean + 2) >> 2)
		dst[i*stride] = byte((int(left[i]) + 3*mean + 2) >> 2)
	}
}

// predictDirection copies the pixels at the main side of the block in a direction.
//
// Parameters:
//   - dst: gets the pixels.
//   - stride: the distance between two lines that are parallel to the main side.
//   - step: the distance between two pixels in such a line.
//   - size: the size of the block.
//   - mode: the mode as if the main side was at the top.
//   - main, other: the pixels at the two sides.
//   - isLuma: refer to [predictor.predict].
func predictDirection(dst []byte, stride, step, size, mode int, main, other *side, isLuma bool) {
	// The line starts with the pixels that come from the other side.
	const start = 32
	var line [3*start + 1]byte
	pix, more := &main.pixels, 0
	slope := mode - modeVertical
	if slope >= 0 {
		slope = slopes[slope]
		more = (size*slope + 31) >> 5
		if size <= 16 {
			soften(line[start:][:size+more], pix[1:])
		} else {
			ramp(line[start:][:32], pix[1], pix[33])
			ramp(line[start+32:][:more], pix[32], pix[64])
		}
	} else {
		inverse := inverseSlopes[-slope]
		slope = -slopes[-slope]
		var second [start + 1]byte
		line[start-1], second[0] = pix[0], other.pixels[0]
		if size <= 16 {
			copy(line[start:], pix[1:][:size])
			copy(second[1:], other.pixels[1:][:size])
		} else {
			ramp(line[start:][:32], pix[0], pix[32])
			ramp(second[1:], other.pixels[0], other.pixels[32])
		}
		sum := middle
		for i := 1; i < (31-size*slope)>>5; i++ {
			sum += inverse
			line[start-1-i] = second[sum>>8]
		}
	}

	sum := 0
	for y := range size {
		sum += slope
		src, part := line[start+sum>>5:][:size+1], sum&31
		out := dst[y*stride:]
		if part == 0 && step == 1 {
			copy(out, src[:size])
			continue
		}
		for x := range size {
			out[x*step] = byte(((32-part)*int(src[x]) + part*int(src[x+1]) + 16) >> 5)
		}
	}
	if mode == modeVertical && isLuma {
		// The first pixel of each line gets half of the change along the other side.
		corner := int(other.pixels[0])
		for y := range size {
			at := y * stride
			dst[at] = pixels.ClipUint8(int(dst[at]) + (int(other.pixels[y+1])-corner)>>1)
		}
	}
}
