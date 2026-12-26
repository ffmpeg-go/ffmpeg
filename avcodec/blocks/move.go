// Movement of blocks by parts of a pixel
// Copyright (c) 2000, 2001 Fabrice Bellard
// Copyright (c) 2002-2004 Michael Niedermayer <michaelni@gmx.at>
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

// Ported to Go from libavcodec/hpeldsp.c and libavcodec/qpeldsp.c in FFmpeg 9.1.

package blocks

import "github.com/avsuite-go/ffmpeg/internal/kernel"

// Mode tells how a function that moves a block writes the result.
type Mode int

const (
	Put        Mode = iota // Round up.
	PutNoRound             // Round down.
	Average                // Round up, and calculate the average with the old contents.
	Modes
)

// These are the indexes of the block sizes in tables. A block has 16 or 8 columns.
const (
	Size16 = iota
	Size8
	Sizes
)

// HalfPel copies a block that moves by half pixels.
//
// Parameters:
//   - dst: gets the block.
//   - src: the pixels. It starts with the whole part of the position.
//   - stride: the distance between two rows in dst and src.
//   - height: the number of rows.
type HalfPel func(dst, src []byte, stride, height int)

// HalfPels has the functions for each mode, block size and position. Bit 0 of the position is half a pixel to the right,
// and bit 1 is half a pixel down.
var HalfPels = func() (table [Modes][Sizes][4]*kernel.Table[HalfPel]) {
	for size, width := range []int{16, 8} {
		for mode := range Modes {
			for position := range 4 {
				table[mode][size][position] = kernel.New(newHalfPel(mode, width, position))
			}
		}
	}
	return table
}()

// SmallHalfPels has the functions of [HalfPels] for blocks with 4 and 2 columns. As in FFmpeg, one of them is not correct: for 2
// columns, half a pixel to the right and down, Average is the same as Put.
var SmallHalfPels = func() (table [Modes][2][4]HalfPel) {
	for size, width := range []int{4, 2} {
		for mode := range Modes {
			for position := range 4 {
				table[mode][size][position] = newHalfPel(mode, width, position)
			}
		}
	}
	table[Average][1][3] = table[Put][1][3]
	return table
}()

// newHalfPel makes the plain version of a function in [HalfPels].
//
// Parameters:
//   - mode: how to write the result.
//   - width: the number of columns.
//   - position: the part of the pixel. Refer to HalfPels.
func newHalfPel(mode Mode, width, position int) HalfPel {
	round := uint32(1)
	if mode == PutNoRound {
		round = 0
	}
	average := mode == Average
	switch position {
	case 0:
		return func(dst, src []byte, stride, height int) {
			for y := range height {
				d, s := dst[y*stride:][:width], src[y*stride:][:width]
				if average {
					averageRows(d, d, s, 1)
				} else {
					copy(d, s)
				}
			}
		}
	case 1, 2:
		return func(dst, src []byte, stride, height int) {
			next := 1
			if position == 2 {
				next = stride
			}
			var row [16]byte
			for y := range height {
				d, s := dst[y*stride:][:width], src[y*stride:]
				if average {
					averageRows(row[:width], s, s[next:], 1)
					averageRows(d, d, row[:width], 1)
				} else {
					averageRows(d, s, s[next:], round)
				}
			}
		}
	}
	return func(dst, src []byte, stride, height int) {
		for y := range height {
			d, a, b := dst[y*stride:][:width], src[y*stride:][:width+1], src[(y+1)*stride:][:width+1]
			sum := uint32(a[0]) + uint32(b[0]) + round + 1
			for x := range d {
				next := uint32(a[x+1]) + uint32(b[x+1])
				v := (sum + next) >> 2
				if average {
					v = (uint32(d[x]) + v + 1) >> 1
				}
				d[x], sum = byte(v), next+round+1
			}
		}
	}
}

// averageRows calculates the average of two rows.
//
// Parameters:
//   - dst: gets the averages. Its length is the number of values.
//   - a, b: the rows.
//   - round: 1 to round up, and 0 to round down.
func averageRows(dst, a, b []byte, round uint32) {
	a, b = a[:len(dst)], b[:len(dst)]
	for x := range dst {
		dst[x] = byte((uint32(a[x]) + uint32(b[x]) + round) >> 1)
	}
}

// averageBlocks calculates the average of two blocks.
//
// Parameters:
//   - dst, a, b: the blocks.
//   - dstStride, aStride, bStride: the distance between two rows.
//   - width, height: the size.
//   - round: refer to [averageRows].
func averageBlocks(dst []byte, dstStride int, a []byte, aStride int, b []byte, bStride, width, height int, round uint32) {
	for y := range height {
		averageRows(dst[y*dstStride:][:width], a[y*aStride:], b[y*bStride:], round)
	}
}

// AverageNoRound calculates the average of two blocks with the size 8x8, and rounds down.
//
// Parameters: refer to averageBlocks.
func AverageNoRound(dst []byte, dstStride int, a []byte, aStride int, b []byte, bStride int) {
	averageBlock.Best(dst, dstStride, a, aStride, b, bStride, 8, 8, 0)
}

// QuarterFilter has the memory for the steps of a move by quarters of a pixel.
type QuarterFilter struct {
	horizontal [16 * 17]byte
	vertical   [16 * 16]byte
}

// Move copies a block that moves by quarters of a pixel with the filter of MPEG-4.
//
// Parameters:
//   - mode: how to write the result.
//   - dst: gets the block.
//   - src: the pixels. It starts with the whole part of the position.
//   - stride: the distance between two rows in dst and src.
//   - width: the number of columns and rows, 8 or 16.
//   - position: bits 0 and 1 are the quarters to the right, and bits 2 and 3 are the quarters down.
func (f *QuarterFilter) Move(mode Mode, dst, src []byte, stride, width, position int) {
	right, down := position&3, position>>2
	round := uint32(1)
	if mode == PutNoRound {
		round = 0
	}
	horizontal, vertical := f.horizontal[:], f.vertical[:]
	block, blockStride := src, stride
	if right != 0 {
		rows := width
		if down != 0 {
			rows++ // The vertical filter reads one more row.
		}
		filterRows.Best(horizontal, src, stride, width, rows, round)
		if right != 2 {
			averageBlock.Best(horizontal, 16, horizontal, 16, src[right>>1:], stride, width, rows, round)
		}
		block, blockStride = horizontal, 16
	}
	if down != 0 {
		filterColumns.Best(vertical, block, blockStride, width, round)
		if down != 2 {
			averageBlock.Best(vertical, 16, vertical, 16, block[(down>>1)*blockStride:], blockStride, width, width, round)
		}
		block, blockStride = vertical, 16
	}
	if mode == Average {
		averageBlock.Best(dst, stride, dst, stride, block, blockStride, width, width, 1)
		return
	}
	for y := range width {
		copy(dst[y*stride:][:width], block[y*blockStride:])
	}
}

// MoveOld is [QuarterFilter.Move] with the error of old versions of FFmpeg. If both parts of the position are in the middle between
// two half pixels, they used the average of more pixels.
//
// Parameters: refer to Move.
func (f *QuarterFilter) MoveOld(mode Mode, dst, src []byte, stride, width, position int) {
	right, down := position&3, position>>2
	if right&1 == 0 || down == 0 {
		f.Move(mode, dst, src, stride, width, position)
		return
	}
	round := uint32(1)
	if mode == PutNoRound {
		round = 0
	}
	var middle [16 * 16]byte // The pixels that are half a pixel to the right and down.
	filterRows.Best(f.horizontal[:], src, stride, width, width+1, round)
	filterColumns.Best(f.vertical[:], src[right>>1:], stride, width, round)
	filterColumns.Best(middle[:], f.horizontal[:], 16, width, round)
	corner, horizontal := src[down>>1*stride+right>>1:], f.horizontal[down>>1*16:]
	for y := range width {
		row, full, across, along, both := dst[y*stride:][:width], corner[y*stride:], horizontal[y*16:], f.vertical[y*16:], middle[y*16:]
		for x := range row {
			var v uint32
			if down == 2 {
				v = (uint32(along[x]) + uint32(both[x]) + round) >> 1
			} else {
				v = (uint32(full[x]) + uint32(across[x]) + uint32(along[x]) + uint32(both[x]) + 1 + round) >> 2
			}
			if mode == Average {
				v = (uint32(row[x]) + v + 1) >> 1
			}
			row[x] = byte(v)
		}
	}
}

// These are the functions for quarter pixels that use most of the time.
var (
	averageBlock  = kernel.New(averageBlocks)
	filterRows    = kernel.New(lowpassRows)
	filterColumns = kernel.New(lowpassColumns)
)

// lowpassRows filters the rows of a block to get the pixels in the middle between two columns. The filter does not read more
// than one pixel after the block. It uses a mirror of the block for the other pixels.
//
// Parameters:
//   - dst: gets the block. The distance between two rows is 16.
//   - src: the pixels.
//   - stride: the distance between two rows in src.
//   - width, height: the size of the block.
//   - round: refer to [averageRows].
func lowpassRows(dst, src []byte, stride, width, height int, round uint32) {
	var line [16 + 7]int32
	for y := range height {
		s := src[y*stride:][:width+1]
		for x, v := range s {
			line[x+3] = int32(v)
		}
		mirrorEnds(line[:], width)
		filterLine(dst[y*16:][:width], &line, 1, int32(15+round))
	}
}

// lowpassColumns filters the columns of a block. Refer to [lowpassRows].
//
// Parameters:
//   - dst, src, stride, round: refer to lowpassRows.
//   - width: the number of columns and rows.
func lowpassColumns(dst, src []byte, stride, width int, round uint32) {
	var line [16 + 7]int32
	for x := range width {
		for y := range width + 1 {
			line[y+3] = int32(src[y*stride+x])
		}
		mirrorEnds(line[:], width)
		filterLine(dst[x:][:(width-1)*16+1], &line, 16, int32(15+round))
	}
}

// mirrorEnds writes the three values before and after a line.
//
// Parameters:
//   - line: the values. The first value of the line is at index 3.
//   - width: the index of the last value from the start of the line.
func mirrorEnds[T any](line []T, width int) {
	for i := range 3 {
		line[2-i] = line[3+i]
		line[width+4+i] = line[width+3-i]
	}
}

// filterLine calculates the values in the middle between the values of a line.
//
// Parameters:
//   - dst: gets the values.
//   - line: refer to [mirrorEnds].
//   - step: the distance between two values in dst.
//   - round: the value to add before the shift.
func filterLine(dst []byte, line *[23]int32, step int, round int32) {
	for i, x := 0, 0; i < len(dst); i, x = i+step, x+1 {
		l := line[x:][:8]
		v := (l[3]+l[4])*20 - (l[2]+l[5])*6 + (l[1]+l[6])*3 - (l[0] + l[7])
		dst[i] = clipByte((v + round) >> 5)
	}
}

// clipByte limits a value to the range of a byte.
func clipByte(v int32) byte { return byte(min(max(v, 0), 255)) }

// Median returns the number that is between two other numbers.
//
// Parameters:
//   - a, b, c: the numbers.
func Median[T int | int16 | int32](a, b, c T) T { return max(min(a, b), min(max(a, b), c)) }

// Draft4 calculates the transform of 4 values that was in the first drafts of H.264. SVQ3 and RealVideo 3 and 4 use it.
//
// Parameters:
//   - a, b, c, d: the values.
func Draft4(a, b, c, d int32) (w, x, y, z int32) {
	even, odd := 13*(a+c), 13*(a-c)
	low, high := 7*b-17*d, 17*b+7*d
	return even + high, odd + low, odd - low, even - high
}
