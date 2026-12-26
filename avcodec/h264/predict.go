// Prediction of H.264 blocks from their neighbors
// Copyright (c) 2003-2011 Michael Niedermayer <michaelni@gmx.at>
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

// Ported to Go from libavcodec/h264pred_template.c in FFmpeg 9.1.

package h264

// sample is the type of one value in a picture: uint8 for a depth of 8 bits, and uint16 for the other depths.
type sample interface{ ~uint8 | ~uint16 }

// The directions of the prediction for a 4x4 or 8x8 block of luma. The stream can contain the first nine. The decoder
// uses the others when a neighbor is not available.
const (
	predictVertical = iota
	predictHorizontal
	predictMean
	predictDownLeft
	predictDownRight
	predictVerticalRight
	predictHorizontalDown
	predictVerticalLeft
	predictHorizontalUp
	predictMeanLeft
	predictMeanTop
	predictMiddle
)

// The modes of the prediction for a 16x16 block of luma and for a block of chroma. The stream can contain the first
// four. The decoder uses the others when a neighbor is not available.
const (
	wholeMean = iota
	wholeHorizontal
	wholeVertical
	wholePlane
	wholeMeanLeft
	wholeMeanTop
	wholeMiddle
	// In a frame with adaptive fields, only one half of the left neighbor can be available. "L" is the left neighbor
	// and "T" is the top one. The first two letters are the two halves of the left neighbor.
	wholeMeanL0T
	wholeMean0LT
	wholeMeanL00
	wholeMean0L0
)

// fillBlock writes one value to all samples of a block.
//
// Parameters:
//   - pix: the plane.
//   - at: the position of the first sample.
//   - stride: the distance between two rows.
//   - width, height: the size of the block.
//   - value: the value.
func fillBlock[P sample](pix []P, at, stride, width, height int, value P) {
	for range height {
		row := pix[at : at+width]
		for x := range row {
			row[x] = value
		}
		at += stride
	}
}

// sumRow adds samples of one row.
//
// Parameters:
//   - pix: the plane.
//   - at: the position of the first sample.
//   - n: the number of samples.
func sumRow[P sample](pix []P, at, n int) uint32 {
	sum := uint32(0)
	for _, v := range pix[at : at+n] {
		sum += uint32(v)
	}
	return sum
}

// sumColumn adds samples of one column.
//
// Parameters:
//   - pix: the plane.
//   - at: the position of the first sample.
//   - stride: the distance between two rows.
//   - n: the number of samples.
func sumColumn[P sample](pix []P, at, stride, n int) uint32 {
	sum := uint32(0)
	for range n {
		sum += uint32(pix[at])
		at += stride
	}
	return sum
}

// edges has the samples around a small block of size n in one line: the left column from the bottom to the top, the
// corner at index n, and the top row with its extension to the right. All directions read this line, thus the 4x4 and
// the 8x8 blocks can use the same code.
type edges[P sample] struct {
	line [32]P
	n    int
}

// loadLeft reads the left column.
//
// Parameters:
//   - pix, at, stride: refer to [fillBlock].
func (e *edges[P]) loadLeft(pix []P, at, stride int) {
	at--
	for i := e.n - 1; i >= 0; i-- {
		e.line[i] = pix[at]
		at += stride
	}
}

// loadCorner reads the sample above the left column.
//
// Parameters:
//   - pix, at, stride: refer to [fillBlock].
func (e *edges[P]) loadCorner(pix []P, at, stride int) { e.line[e.n] = pix[at-stride-1] }

// loadTop reads the row above the block and the samples to the right of this row.
//
// Parameters:
//   - pix, at, stride: refer to [fillBlock].
//   - right: true if the samples to the right are available. If not, the last sample of the row replaces them.
func (e *edges[P]) loadTop(pix []P, at, stride int, right bool) {
	at -= stride
	top := e.line[e.n+1:]
	if right {
		copy(top[:2*e.n], pix[at:at+2*e.n])
		return
	}
	copy(top[:e.n], pix[at:at+e.n])
	last := top[e.n-1]
	for i := e.n; i < 2*e.n; i++ {
		top[i] = last
	}
}

// smooth3 returns the weighted mean of three samples, with a double weight for the one in the middle.
//
// Parameters:
//   - a, b, c: the samples.
func smooth3[P sample](a, b, c P) P { return P((uint32(a) + 2*uint32(b) + uint32(c) + 2) >> 2) }

// smooth2 returns the mean of two samples.
//
// Parameters:
//   - a, b: the samples.
func smooth2[P sample](a, b P) P { return P((uint32(a) + uint32(b) + 1) >> 1) }

// filterLeft applies the low-pass filter for 8x8 blocks to the left column.
//
// Parameters:
//   - corner: true if the sample above the column is available.
func (e *edges[P]) filterLeft(corner bool) {
	n := e.n
	above := e.line[n-1]
	if corner {
		above = e.line[n]
	}
	for i := n - 1; i > 0; i-- {
		v := e.line[i]
		e.line[i] = smooth3(above, v, e.line[i-1])
		above = v
	}
	e.line[0] = smooth3(above, e.line[0], e.line[0])
}

// filterTop applies the low-pass filter for 8x8 blocks to the top row and its extension.
//
// Parameters:
//   - corner: true if the sample to the left of the row is available.
func (e *edges[P]) filterTop(corner bool) {
	top := e.line[e.n+1 : 3*e.n+1]
	before := top[0]
	if corner {
		before = e.line[e.n]
	}
	for i := range len(top) - 1 {
		v := top[i]
		top[i] = smooth3(before, v, top[i+1])
		before = v
	}
	last := len(top) - 1
	top[last] = smooth3(before, top[last], top[last])
}

// draw makes a block with one of the directions that are not horizontal or vertical. The necessary samples must be in
// the line.
//
// Parameters:
//   - direction: the direction.
//   - pix, at, stride: refer to [fillBlock].
func (e *edges[P]) draw(direction int, pix []P, at, stride int) {
	n, line := e.n, &e.line
	switch direction {
	case predictDownLeft:
		// Each row is the row above it, moved by one sample.
		var three [16]P
		top := line[n+1 : 3*n+2]
		top[2*n] = top[2*n-1]
		for i := range 2*n - 1 {
			three[i] = smooth3(top[i], top[i+1], top[i+2])
		}
		for y := range n {
			copy(pix[at:at+n], three[y:])
			at += stride
		}
	case predictDownRight:
		var three [17]P
		for i := 1; i < 2*n; i++ {
			three[i] = smooth3(line[i-1], line[i], line[i+1])
		}
		for y := range n {
			copy(pix[at:at+n], three[n-y:])
			at += stride
		}
	case predictVerticalLeft:
		var two, three [12]P
		top := line[n+1 : 3*n+1]
		for i := range n + n/2 {
			two[i] = smooth2(top[i], top[i+1])
			three[i] = smooth3(top[i], top[i+1], top[i+2])
		}
		for y := 0; y < n; y += 2 {
			copy(pix[at:at+n], two[y/2:])
			copy(pix[at+stride:at+stride+n], three[y/2:])
			at += 2 * stride
		}
	case predictVerticalRight:
		for x := range n {
			pix[at+x] = smooth2(line[n+x], line[n+x+1])
			pix[at+stride+x] = smooth3(line[n+x-1], line[n+x], line[n+x+1])
		}
		// Each other row is the row two lines above it, moved by one sample.
		for y := 2; y < n; y++ {
			row := at + y*stride
			copy(pix[row+1:row+n], pix[row-2*stride:])
			pix[row] = smooth3(line[n-y], line[n-y+1], line[n-y+2])
		}
	case predictHorizontalDown:
		// Each row is the row above it, moved by two samples.
		var both [24]P
		for i := range n {
			both[2*i] = smooth2(line[i], line[i+1])
			both[2*i+1] = smooth3(line[i], line[i+1], line[i+2])
		}
		for i := range n - 2 {
			both[2*n+i] = smooth3(line[n+i], line[n+i+1], line[n+i+2])
		}
		for y := range n {
			copy(pix[at:at+n], both[2*(n-1-y):])
			at += stride
		}
	case predictHorizontalUp:
		var both [24]P
		last := line[0]
		for i := range both {
			both[i] = last
		}
		for i := range n - 1 {
			a, b, c := line[n-1-i], line[n-2-i], last
			if i < n-2 {
				c = line[n-3-i]
			}
			both[2*i] = smooth2(a, b)
			both[2*i+1] = smooth3(a, b, c)
		}
		for y := range n {
			copy(pix[at:at+n], both[2*y:])
			at += stride
		}
	}
}

// needsLeft and needsTop have one bit for each direction that reads the left column or the top row.
const (
	needsLeft = 1<<predictHorizontal | 1<<predictMean | 1<<predictDownRight | 1<<predictVerticalRight |
		1<<predictHorizontalDown | 1<<predictHorizontalUp | 1<<predictMeanLeft
	needsTop = 1<<predictVertical | 1<<predictMean | 1<<predictDownLeft | 1<<predictDownRight |
		1<<predictVerticalRight | 1<<predictHorizontalDown | 1<<predictVerticalLeft | 1<<predictMeanTop
	needsCorner = 1<<predictDownRight | 1<<predictVerticalRight | 1<<predictHorizontalDown
)

// predict4x4 predicts a 4x4 block of luma.
//
// Parameters:
//   - direction: the direction.
//   - pix, at, stride: refer to [fillBlock].
//   - right: true if the samples above and to the right are available.
//   - middle: the value in the middle of the range.
func predict4x4[P sample](direction int, pix []P, at, stride int, right bool, middle P) {
	switch direction {
	case predictVertical:
		top := pix[at-stride : at-stride+4]
		for y := range 4 {
			copy(pix[at+y*stride:at+y*stride+4], top)
		}
		return
	case predictHorizontal:
		for range 4 {
			row := pix[at-1 : at+4]
			row[1], row[2], row[3], row[4] = row[0], row[0], row[0], row[0]
			at += stride
		}
		return
	case predictMean:
		sum := sumRow(pix, at-stride, 4) + sumColumn(pix, at-1, stride, 4)
		fillBlock(pix, at, stride, 4, 4, P((sum+4)>>3))
		return
	case predictMeanLeft:
		fillBlock(pix, at, stride, 4, 4, P((sumColumn(pix, at-1, stride, 4)+2)>>2))
		return
	case predictMeanTop:
		fillBlock(pix, at, stride, 4, 4, P((sumRow(pix, at-stride, 4)+2)>>2))
		return
	case predictMiddle:
		fillBlock(pix, at, stride, 4, 4, middle)
		return
	}
	e := edges[P]{n: 4}
	if needsLeft>>direction&1 != 0 {
		e.loadLeft(pix, at, stride)
	}
	if needsCorner>>direction&1 != 0 {
		e.loadCorner(pix, at, stride)
	}
	if needsTop>>direction&1 != 0 {
		// Only the two directions to the left read the samples to the right.
		e.loadTop(pix, at, stride, right && (direction == predictDownLeft || direction == predictVerticalLeft))
	}
	e.draw(direction, pix, at, stride)
}

// smoothEdges returns the line for an 8x8 block after the low-pass filter.
//
// Parameters:
//   - direction: the direction. It tells which samples are necessary.
//   - pix, at, stride: refer to [fillBlock].
//   - corner, right: true if the samples above and to the left, and above and to the right, are available.
func smoothEdges[P sample](direction int, pix []P, at, stride int, corner, right bool) edges[P] {
	e := edges[P]{n: 8}
	left, top := needsLeft>>direction&1 != 0, needsTop>>direction&1 != 0
	if corner {
		e.loadCorner(pix, at, stride)
	}
	if left {
		e.loadLeft(pix, at, stride)
	}
	if top {
		e.loadTop(pix, at, stride, right)
	}
	middle := e.line[8]
	if left && top {
		middle = smooth3(e.line[7], e.line[8], e.line[9])
	}
	if left {
		e.filterLeft(corner)
	}
	if top {
		e.filterTop(corner)
	}
	e.line[8] = middle
	return e
}

// predict8x8 predicts an 8x8 block of luma.
//
// Parameters:
//   - direction: the direction.
//   - pix, at, stride: refer to [fillBlock].
//   - corner, right: refer to [smoothEdges].
//   - middle: the value in the middle of the range.
func predict8x8[P sample](direction int, pix []P, at, stride int, corner, right bool, middle P) {
	if direction == predictMiddle {
		fillBlock(pix, at, stride, 8, 8, middle)
		return
	}
	e := smoothEdges(direction, pix, at, stride, corner, right)
	switch direction {
	case predictVertical:
		for range 8 {
			copy(pix[at:at+8], e.line[9:17])
			at += stride
		}
	case predictHorizontal:
		for y := range 8 {
			fillBlock(pix, at, stride, 8, 1, e.line[7-y])
			at += stride
		}
	case predictMean:
		sum := sumRow(e.line[:], 0, 8) + sumRow(e.line[:], 9, 8)
		fillBlock(pix, at, stride, 8, 8, P((sum+8)>>4))
	case predictMeanLeft:
		fillBlock(pix, at, stride, 8, 8, P((sumRow(e.line[:], 0, 8)+4)>>3))
	case predictMeanTop:
		fillBlock(pix, at, stride, 8, 8, P((sumRow(e.line[:], 9, 8)+4)>>3))
	default:
		e.draw(direction, pix, at, stride)
	}
}

// predictPlane predicts a block with a plane that has a horizontal and a vertical slope.
//
// Parameters:
//   - pix, at, stride: refer to [fillBlock].
//   - width, height: the size of the block: 8 or 16.
//   - most: the largest value of a sample.
func predictPlane[P sample](pix []P, at, stride, width, height int, most int32) {
	// slope adds the differences between samples with the same distance from the middle of an edge.
	slope := func(first, step, n int) int32 {
		sum := int32(0)
		for k := 1; k <= n/2; k++ {
			sum += int32(k) * (int32(pix[first+(n/2-1+k)*step]) - int32(pix[first+(n/2-1-k)*step]))
		}
		if n == 16 {
			return (5*sum + 32) >> 6
		}
		return (17*sum + 16) >> 5
	}
	horizontal := slope(at-stride, 1, width)
	vertical := slope(at-1, stride, height)
	start := 16*(int32(pix[at-1+(height-1)*stride])+int32(pix[at-stride+width-1])+1) -
		int32(width/2-1)*horizontal - int32(height/2-1)*vertical
	for range height {
		row, v := pix[at:at+width], start
		for x := range row {
			row[x] = P(clip(v>>5, most))
			v += horizontal
		}
		start += vertical
		at += stride
	}
}

// clip limits a value to the range from 0 to most.
//
// Parameters:
//   - v: the value.
//   - most: the largest result.
func clip(v, most int32) int32 {
	if uint32(v) > uint32(most) {
		return ^(v >> 31) & most
	}
	return v
}

// predict16x16 predicts a 16x16 block of luma.
//
// Parameters:
//   - mode: the mode.
//   - pix, at, stride: refer to [fillBlock].
//   - most: the largest value of a sample.
func predict16x16[P sample](mode int, pix []P, at, stride int, most int32) {
	mean := func(sum uint32, shift int) { fillBlock(pix, at, stride, 16, 16, P((sum+1<<shift>>1)>>shift)) }
	switch mode {
	case wholeMean:
		mean(sumRow(pix, at-stride, 16)+sumColumn(pix, at-1, stride, 16), 5)
	case wholeMeanLeft:
		mean(sumColumn(pix, at-1, stride, 16), 4)
	case wholeMeanTop:
		mean(sumRow(pix, at-stride, 16), 4)
	case wholeMiddle:
		mean(uint32(most+1)>>1, 0)
	default:
		predictWhole(mode, pix, at, stride, 16, 16, most)
	}
}

// predictWhole predicts a block with one of the modes that are the same for luma and chroma.
//
// Parameters:
//   - mode: [wholeVertical], [wholeHorizontal] or [wholePlane].
//   - pix, at, stride, width, height: refer to [fillBlock].
//   - most: the largest value of a sample.
func predictWhole[P sample](mode int, pix []P, at, stride, width, height int, most int32) {
	switch mode {
	case wholeVertical:
		top := pix[at-stride : at-stride+width]
		for range height {
			copy(pix[at:at+width], top)
			at += stride
		}
	case wholeHorizontal:
		for range height {
			fillBlock(pix, at, stride, width, 1, pix[at-1])
			at += stride
		}
	case wholePlane:
		predictPlane(pix, at, stride, width, height, most)
	}
}

// predictChroma predicts a block of chroma with a width of 8 samples.
//
// Parameters:
//   - mode: the mode.
//   - pix, at, stride: refer to [fillBlock].
//   - height: the height: 8 or 16.
//   - most: the largest value of a sample.
func predictChroma[P sample](mode int, pix []P, at, stride, height int, most int32) {
	switch mode {
	case wholeVertical, wholeHorizontal, wholePlane:
		predictWhole(mode, pix, at, stride, 8, height, most)
		return
	}
	// The mean modes use one value for each 4x4 block. A flag tells which edges a block uses.
	const left, top = 1, 2
	for y := range height / 4 {
		for x := range 2 {
			use := 0
			switch mode {
			case wholeMean, wholeMean0LT:
				switch {
				case x == 0 && y == 0:
					if use = left | top; mode == wholeMean0LT {
						use = top
					}
				case x == 0:
					use = left
				case y == 0:
					use = top
				default:
					use = left | top
				}
			case wholeMeanTop, wholeMeanL0T:
				if use = top; mode == wholeMeanL0T && x == 0 && y == 0 {
					use = left | top
				}
			case wholeMeanLeft:
				use = left
			case wholeMeanL00:
				if y != 1 {
					use = left
				}
			case wholeMean0L0:
				if y != 0 {
					use = left
				}
			}
			sum, shift := uint32(most+1)>>1, 0
			if use != 0 {
				sum, shift = 0, 1
			}
			if use&left != 0 {
				sum += sumColumn(pix, at+4*y*stride-1, stride, 4)
				shift++
			}
			if use&top != 0 {
				sum += sumRow(pix, at-stride+4*x, 4)
				shift++
			}
			fillBlock(pix, at+4*y*stride+4*x, stride, 4, 4, P((sum+1<<shift>>1)>>shift))
		}
	}
}

// addAlong makes a block without loss: each sample is the sample before it, in the direction of the prediction, plus a
// difference from the stream.
//
// Parameters:
//   - pix, at, stride: refer to [fillBlock].
//   - n: the size of the block: 4 or 8.
//   - block: the differences. The function sets them to zero.
//   - edge: the samples before the block.
//   - vertical: true for the vertical direction, and false for the horizontal one.
func addAlong[P sample](pix []P, at, stride, n int, block []int32, edge []P, vertical bool) {
	block = block[:n*n]
	for y := range n {
		row := pix[at+y*stride : at+y*stride+n]
		for x := range row {
			if vertical {
				edge[x] += P(block[y*n+x])
				row[x] = edge[x]
			} else {
				edge[y] += P(block[y*n+x])
				row[x] = edge[y]
			}
		}
	}
	clear(block)
}
