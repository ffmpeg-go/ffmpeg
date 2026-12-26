// Prediction and filter for the J-pictures of Windows Media Video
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

// Ported to Go from libavcodec/intrax8dsp.c in FFmpeg 9.1.

package intrax8

import "github.com/avsuite-go/ffmpeg/avcodec/blocks"

// These are the positions of the pixels around a block in [border]. Each part has eight pixels, but the corner has one.
//
//	  | farAbove |
//	c | above    | right
//	--+----------+
//	  | block    |
//
// The two columns to the left of the block are farLeft and left. They start with the lowest pixel.
const (
	farLeft  = 0
	left     = 8
	corner   = 16
	above    = 17
	right    = 25
	farAbove = 33
)

// border has the pixels around a block. The predictions use these.
type border [farAbove + 8]byte

// These bits tell which adjacent blocks are not in the picture.
const (
	noLeft = 1 << iota
	noAbove
	noRight
)

// read copies the pixels around a block. It calculates the pixels that are not in the picture. The results are the difference
// between the largest and the smallest pixel, and the sum of the pixels near the block.
//
// Parameters:
//   - p: the plane.
//   - at: the position of the block in the plane.
//   - edges: the blocks that are not in the picture.
func (b *border) read(p *blocks.Plane, at, edges int) (difference, sum int) {
	const middle, count = 0x80, 8 + 1 + 8 + 2
	if edges&noLeft != 0 && edges&noAbove != 0 {
		fill(b[:], middle)
		return 0, middle * count
	}
	least, most := 255, 0
	add := func(v byte) {
		sum += int(v)
		least, most = min(least, int(v)), max(most, int(v))
	}
	if edges&noLeft == 0 {
		for i := range 8 {
			pixels := p.Pix[at+i*p.Stride-2:][:2]
			b[farLeft+7-i], b[left+7-i] = pixels[0], pixels[1]
			add(pixels[1])
		}
	}
	if edges&noAbove == 0 {
		copy(b[above:][:16], p.Pix[at-p.Stride:])
		copy(b[farAbove:], p.Pix[at-2*p.Stride:][:8])
		for _, v := range b[above:right] {
			add(v)
		}
		if edges&noRight != 0 {
			fill(b[right:farAbove], b[right-1])
		}
	}
	switch mean := (sum + 4) >> 3; {
	case edges&noLeft != 0:
		fill(b[:above], byte(mean))
		sum += 9 * mean
	case edges&noAbove != 0:
		fill(b[corner:], byte(mean))
		sum += 9 * mean
	default:
		b[corner] = p.Pix[at-p.Stride-1]
		sum += int(b[corner])
	}
	return most - least, sum + int(b[right]) + int(b[right+1])
}

// fill sets all bytes to a value.
//
// Parameters:
//   - dst: the bytes.
//   - v: the value.
func fill(dst []byte, v byte) {
	for i := range dst {
		dst[i] = v
	}
}

// predictions has the functions that predict a block for each direction.
//
// Their parameters are the pixels around the block, the pixels of the block, and the distance between two rows.
var predictions = [12]func(b *border, dst []byte, stride int){
	predictSmooth,
	func(b *border, dst []byte, stride int) {
		predict(dst, stride, func(x, y int) byte { return b[above+min(2*y+x+2, 15)] })
	},
	func(b *border, dst []byte, stride int) {
		copyRows(dst, stride, func(y int) []byte { return b[above+1+y:] })
	},
	func(b *border, dst []byte, stride int) {
		copyRows(dst, stride, func(y int) []byte { return b[above+(y+1)>>1:] })
	},
	func(b *border, dst []byte, stride int) {
		predict(dst, stride, func(x, _ int) byte { return mean(b[above+x], b[farAbove+x]) })
	},
	func(b *border, dst []byte, stride int) {
		predict(dst, stride, func(x, y int) byte {
			if 2*x < y {
				return b[left+9+2*x-y]
			}
			return b[above+x-(y+1)>>1]
		})
	},
	func(b *border, dst []byte, stride int) {
		copyRows(dst, stride, func(y int) []byte { return b[corner-y:] })
	},
	func(b *border, dst []byte, stride int) {
		predict(dst, stride, func(x, y int) byte {
			if at := x - 2*y; at > 0 {
				return mean(b[corner-1+at], b[corner+at])
			}
			return b[left+8-y+x>>1]
		})
	},
	func(b *border, dst []byte, stride int) {
		predict(dst, stride, func(_, y int) byte { return mean(b[farLeft+7-y], b[left+7-y]) })
	},
	func(b *border, dst []byte, stride int) {
		predict(dst, stride, func(x, y int) byte { return b[left+6-min(x+y, 6)] })
	},
	func(b *border, dst []byte, stride int) {
		predict(dst, stride, func(x, y int) byte { return byte((int(b[left+7-y])*(8-x) + int(b[above+x])*x + 4) >> 3) })
	},
	func(b *border, dst []byte, stride int) {
		predict(dst, stride, func(x, y int) byte { return byte((int(b[left+7-y])*y + int(b[above+x])*(8-y) + 4) >> 3) })
	},
}

// predict writes the pixels of a block.
//
// Parameters:
//   - dst, stride: the pixels.
//   - pixel: returns the pixel at a position.
func predict(dst []byte, stride int, pixel func(x, y int) byte) {
	for y := range 8 {
		row := dst[y*stride:][:8]
		for x := range row {
			row[x] = pixel(x, y)
		}
	}
}

// copyRows writes the rows of a block.
//
// Parameters:
//   - dst, stride: the pixels.
//   - row: returns the pixels of a row. They can have more pixels after them.
func copyRows(dst []byte, stride int, row func(y int) []byte) {
	for y := range 8 {
		copy(dst[y*stride:][:8], row(y))
	}
}

// mean returns the mean value of two pixels.
//
// Parameters:
//   - a, b: the pixels.
func mean(a, b byte) byte { return byte((int(a) + int(b) + 1) >> 1) }

// smoothWeights has the weights of the sums above the block and to the left of it for each pixel.
var smoothWeights = [64][2]uint16{
	{640, 640}, {669, 480}, {708, 354}, {748, 257}, {792, 198}, {760, 143}, {808, 101}, {772, 72},
	{480, 669}, {537, 537}, {598, 416}, {661, 316}, {719, 250}, {707, 185}, {768, 134}, {745, 97},
	{354, 708}, {416, 598}, {488, 488}, {564, 388}, {634, 317}, {642, 241}, {716, 179}, {706, 132},
	{257, 748}, {316, 661}, {388, 564}, {469, 469}, {543, 395}, {571, 311}, {655, 238}, {660, 180},
	{198, 792}, {250, 719}, {317, 634}, {395, 543}, {469, 469}, {507, 380}, {597, 299}, {616, 231},
	{161, 855}, {206, 788}, {266, 710}, {340, 623}, {411, 548}, {455, 455}, {548, 366}, {576, 288},
	{122, 972}, {159, 914}, {211, 842}, {276, 758}, {341, 682}, {389, 584}, {483, 483}, {520, 390},
	{110, 1172}, {144, 1107}, {193, 1028}, {254, 932}, {317, 846}, {366, 731}, {458, 611}, {499, 499},
}

// predictSmooth calculates each pixel from the complete border. The weight of a pixel in the border becomes smaller by the square
// root of two for each step of distance.
//
// Parameters: refer to [predictions].
func predictSmooth(b *border, dst []byte, stride int) {
	var rows, columns [2][8]uint16 // The first index is 1 for the odd distances.
	add := func(sums *[2][8]uint16, v byte, i, first int) {
		for j := first; j < 8; j++ {
			distance := max(i-j, j-i)
			sums[distance&1][j] += uint16(v) << 4 >> (distance >> 1)
		}
	}
	for i := range 8 {
		add(&rows, b[left+7-i], i, 0)
		add(&columns, b[above+i], i, 0)
	}
	// Only the last pixels of the block use the pixels after the first eight.
	for i := 8; i < 12; i++ {
		add(&columns, b[above+i], i, 5+(i-8)>>1<<1)
	}
	const root = 181 // 256 / sqrt(2)
	for i := range 8 {
		rows[0][i] += uint16((uint32(rows[1][i])*root + 128) >> 8)
		columns[0][i] += uint16((uint32(columns[1][i])*root + 128) >> 8)
	}
	predict(dst, stride, func(x, y int) byte {
		weights := &smoothWeights[8*y+x]
		return byte((uint32(columns[0][x])*uint32(weights[0]) + uint32(rows[0][y])*uint32(weights[1]) + 0x8000) >> 16)
	})
}

// filterEdge filters the pixels on both sides of the edge of a block.
//
// Parameters:
//   - pix: the pixels of the plane.
//   - at: the position of the first pixel after the edge.
//   - across: the distance between two pixels in the direction across the edge.
//   - along: the distance between two pixels in the direction of the edge.
//   - quantizer: the quantizer. The function changes only small differences.
func filterEdge(pix []byte, at, across, along, quantizer int) {
	limit := (quantizer + 10) >> 3 // Smaller differences are flat.
	for range 8 {
		var p [10]int
		for i := range p {
			p[i] = int(pix[at+(i-5)*across])
		}
		flat := 0
		for i := range p[:9] {
			if difference(p[i], p[i+1]) <= limit {
				flat++
			}
		}
		// The first and the last of the pixels do not have an effect on the range.
		least, most := min(p[1], p[2], p[3], p[4], p[5], p[6], p[7], p[8]), max(p[1], p[2], p[3], p[4], p[5], p[6], p[7], p[8])
		if flat >= 6 && most-least < 2*quantizer {
			pix[at-2*across] = byte((4*p[2] + 3*p[3] + p[7] + 4) >> 3)
			pix[at-across] = byte((3*p[2] + 3*p[4] + 2*p[7] + 4) >> 3)
			pix[at] = byte((2*p[2] + 3*p[5] + 3*p[7] + 4) >> 3)
			pix[at+across] = byte((p[2] + 3*p[6] + 4*p[7] + 4) >> 3)
		} else if change := edgeChange(&p, quantizer); change != 0 {
			pix[at-across] -= byte(change)
			pix[at] += byte(change)
		}
		at += along
	}
}

// edgeChange returns the number that makes the step at an edge smaller.
//
// Parameters:
//   - p: the pixels across the edge.
//   - quantizer: refer to [filterEdge].
func edgeChange(p *[10]int, quantizer int) int {
	// step returns the difference in the middle of four pixels.
	step := func(i int) int { return (2*p[i] - 5*p[i+1] + 5*p[i+2] - 2*p[i+3] + 4) >> 3 }
	edge, size := step(3), p[4]-p[5]
	if max(edge, -edge) >= quantizer || size == 0 || (size < 0) == (edge < 0) {
		return 0
	}
	before, after := step(1), step(5)
	change := max(edge, -edge) - min(max(before, -before), max(after, -after))
	if change <= 0 {
		return 0
	}
	if change = 5 * change >> 3; size < 0 {
		return -min(change, -size>>1)
	}
	return min(change, size>>1)
}

// difference returns the absolute difference between two pixels.
//
// Parameters:
//   - a, b: the pixels.
func difference(a, b int) int { return max(a-b, b-a) }
