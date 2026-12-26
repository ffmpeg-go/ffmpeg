// Intel Indeo 3 decoder, cells
// Copyright (c) 2009 - 2011 Maxim Poliakovski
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

// Ported to Go from libavcodec/indeo3.c in FFmpeg 9.1.

package indeo

import (
	"encoding/binary"

	"github.com/avsuite-go/ffmpeg/avcodec/picture"
)

// The modes of a cell. The mode is the high half of the first byte of its data.
const (
	modeSmall            = 0  // Blocks with 4x4 pixels.
	modeSmallAlternating = 1  // The even rows use a different set of differences.
	modeTall             = 3  // Blocks with 4x8 pixels. The data has each second row.
	modeTallAlternating  = 4  // The two modes together.
	modeLarge            = 10 // Blocks with 8x8 pixels. The data has each second row and column.
	modeTallInter        = 11 // Blocks with 4x8 pixels, only for a cell with a motion vector.
)

// cellReader decodes the blocks of a cell. The buffers have one row above the plane.
type cellReader struct {
	dst, src  []byte // The buffers with the plane and with the prediction. They can be the same.
	stride    int
	isInter   bool         // The cell has a motion vector.
	isTop     bool         // The cell is at the top of the plane.
	isTall    bool         // The data has only each second row.
	isLarge   bool         // The data has only each second column.
	isChange  bool         // The buffer already has the prediction, and the data changes it.
	sets      [2]*deltaSet // The differences for the even rows and for the odd rows of the data.
	isSwapped [2]bool      // The two pairs of a code for four pixels have the opposite sequence.
}

// readCell reads the data of a cell.
//
// Parameters:
//   - p: the plane.
//   - c: the cell.
func (d *indeo3) readCell(p *indeo3Plane, c *cell) error {
	if d.position >= len(d.data) {
		return picture.Invalid("size of the data")
	}
	mode, number := d.data[d.position]>>4, int(d.data[d.position]&15)
	to, from, err := p.find(c)
	if err != nil {
		return err
	}
	buffer := p.buffers[d.current]
	b := cellReader{
		dst: buffer, src: p.buffers[d.current^1], stride: p.stride, isInter: c.hasVector, isTop: c.y == 0,
		isTall: mode >= modeTall, isLarge: mode == modeLarge, isChange: c.hasVector && mode >= modeLarge,
	}
	switch {
	case !c.hasVector:
		b.src, from = buffer, to-p.stride
	case b.isChange:
		if err := d.copyCell(p, c); err != nil {
			return err
		}
	}
	first, second := number+d.setOffset, number+d.setOffset
	if mode == modeSmallAlternating || mode == modeTallAlternating {
		numbers := int(d.alternative[number])
		first, second = numbers>>4+d.setOffset, numbers&15+d.setOffset
	} else {
		number += d.setOffset
	}
	if first >= len(d.sets) || second >= len(d.sets) {
		return picture.Invalid("number of a set")
	}
	const firstSwapped = 16
	b.sets = [2]*deltaSet{&d.sets[second], &d.sets[first]}
	b.isSwapped = [2]bool{second >= firstSwapped, first >= firstSwapped}
	if number >= 8 && !b.isChange {
		// The set has only multiples of a number.
		row, steps := b.src[from:from+4*c.width], &d.steps[number&7]
		for x, v := range row {
			row[x] = steps[v&127]
		}
	}
	switch mode {
	case modeSmall, modeSmallAlternating, modeLarge:
	case modeTall, modeTallAlternating:
		if c.hasVector {
			return picture.Invalid("mode of a cell with a motion vector")
		}
	case modeTallInter:
		if !c.hasVector {
			return picture.Invalid("mode of a cell without a motion vector")
		}
	default:
		return picture.Invalid("mode of a cell")
	}
	if b.isTall && c.height&1 != 0 || b.isLarge && c.width&1 != 0 {
		return picture.Invalid("size of a cell")
	}
	size, err := b.read(d.data[d.position+1:], c, to, from)
	d.skipData(size + 1)
	return err
}

// The codes for rows and blocks without differences.
const (
	runEmptyTwice  = 249 // This block and the next one have no data.
	runEmpty       = 250 // This block has no data. It gets the prediction only if the cell has a motion vector.
	runCount       = 251 // The next byte has a number of blocks without differences.
	runBlockTwice  = 252 // The rest of this block and the next one have no differences.
	runBlock       = 253 // The rest of this block has no differences.
	firstRun       = 248 // The first code that is not for differences.
	runCountMask   = 0x1f
	runCountEmpty  = 0x20 // The blocks have no data. Refer to runEmpty.
	runCountLimit  = 0x40
	rowsOfBlock    = 4   // The number of rows in the data of a block.
	lastRowsOffset = 257 // This number minus the code is the number of rows, from the start of the block.
)

// read reads the blocks. It returns the number of bytes.
//
// Parameters:
//   - data: the data after the byte with the mode.
//   - c: the cell.
//   - to: the index of the first pixel in the buffer.
//   - from: the index of the first pixel in the prediction.
func (b *cellReader) read(data []byte, c *cell, to, from int) (position int, err error) {
	width, height, scale := 4, 4, 1
	if b.isLarge {
		width = 8
	}
	if b.isTall {
		height, scale = 8, 2
	}
	if b.isChange {
		from = to
	}
	next := func() int {
		if position >= len(data) {
			return -1
		}
		position++
		return int(data[position-1])
	}
	run, isEmpty := 0, false
	for y := 0; y < 4*c.height; y += height {
		for x := 0; x < 4*c.width; x += width {
			dst, src := to+y*b.stride+x, from+y*b.stride+x
			if run > 0 {
				run--
				b.copyRows(dst, src, height, y == 0, isEmpty)
				continue
			}
			for row := 0; row < rowsOfBlock; {
				isFirst := y == 0 && row == 0
				set := b.sets[row&1]
				if b.isLarge || b.isChange {
					set = b.sets[1]
				}
				rows := 1
				code := next()
				switch {
				case code < 0:
					return position, picture.Invalid("size of the data")
				case code < firstRun:
					first, second := 0, code
					if code < set.size {
						if first = next(); first < 0 || first >= min(set.size, firstRun) {
							return position, picture.Invalid("code")
						}
					} else {
						first, second = (code-set.size)/set.base, (code-set.size)%set.base
						if b.isSwapped[row&1] {
							first, second = second, first
						}
					}
					switch {
					case b.isChange && b.isLarge:
						b.changeWide(dst, set.double[first&255], set.double[second&255])
					case b.isChange:
						b.change(dst, set.single[first&255], set.single[second&255])
					case b.isLarge:
						b.addWide(dst, src, set.double[first&255], set.double[second&255], isFirst)
					default:
						b.add(dst, src, set.single[first&255], set.single[second&255], isFirst)
					}
				case code == firstRun:
					return position, picture.Invalid("code")
				case code == runEmpty, code == runEmptyTwice:
					if row != 0 {
						return position, picture.Invalid("position of a code")
					}
					rows = rowsOfBlock
					if b.isInter {
						b.copyRows(dst, src, height, isFirst, true)
					}
					if code == runEmptyTwice {
						run, isEmpty = 1, true
					}
				case code == runCount:
					count := next()
					if count < 0 || count >= runCountLimit || count&runCountMask == 0 {
						return position, picture.Invalid("number of blocks")
					}
					run, isEmpty = count&runCountMask-1, count&runCountEmpty != 0
					rows = rowsOfBlock - row
					b.copyRows(dst, src, rows*scale, isFirst, isEmpty)
				default:
					if code == runBlockTwice {
						run, isEmpty = 1, false
						code = runBlock
					}
					if rows = lastRowsOffset - code - row; rows <= 0 {
						return position, picture.Invalid("position of a code")
					}
					b.copyRows(dst, src, rows*scale, isFirst, false)
				}
				row += rows
				dst += rows * scale * b.stride
				src += rows * scale * b.stride
			}
		}
	}
	return position, nil
}

// lowBits has the bits that a sample with 7 bits uses, for eight samples.
const lowBits = 0x7f7f7f7f7f7f7f7f

// copyRows writes rows of a block that have no differences.
//
// Parameters:
//   - dst, src: the indexes of the first pixel in the buffer and in the prediction.
//   - rows: the number of rows.
//   - isFirst: true for the first row of the cell.
//   - isEmpty: true if a block gets data only from a motion vector.
func (b *cellReader) copyRows(dst, src, rows int, isFirst, isEmpty bool) {
	switch {
	case b.isChange:
	case b.isLarge:
		// An empty block in a run also gets data here. This is the same as in the original decoder.
		above := binary.LittleEndian.Uint64(b.src[src:])
		v, y := above, 0
		if isFirst {
			v = doubleEven(v)
			binary.LittleEndian.PutUint64(b.dst[dst:], (above+v)>>1&lowBits)
			y = 1
		}
		for ; y < rows; y++ {
			binary.LittleEndian.PutUint64(b.dst[dst+y*b.stride:], v)
		}
	case b.isInter || !isEmpty:
		for range rows {
			copy(b.dst[dst:dst+4], b.src[src:])
			dst, src = dst+b.stride, src+b.stride
		}
	}
}

// doubleEven writes each second pixel two times.
//
// Parameters:
//   - v: eight pixels.
func doubleEven(v uint64) uint64 {
	v &= 0x00ff00ff00ff00ff
	return v | v<<8
}

// add writes a row with four pixels. In a tall block this is the second one of two rows, and the first one is the average.
//
// Parameters:
//   - dst, src: the indexes of the first pixel in the buffer and in the prediction.
//   - first, second: the differences.
//   - isFirst: true for the first row of the cell.
func (b *cellReader) add(dst, src int, first, second uint16, isFirst bool) {
	above := binary.LittleEndian.Uint32(b.src[src:])
	v := uint32(uint16(above)+first) | uint32(uint16(above>>16)+second)<<16
	v &= lowBits & 0xffffffff
	if !b.isTall {
		binary.LittleEndian.PutUint32(b.dst[dst:], v)
		return
	}
	binary.LittleEndian.PutUint32(b.dst[dst+b.stride:], v)
	if !isFirst || !b.isTop {
		v = (v + above) >> 1 & (lowBits & 0xffffffff)
	}
	binary.LittleEndian.PutUint32(b.dst[dst:], v)
}

// addWide writes two rows with eight pixels. The parameters are the same as for [cellReader.add].
func (b *cellReader) addWide(dst, src int, first, second uint32, isFirst bool) {
	above := binary.LittleEndian.Uint64(b.src[src:])
	prediction := above
	if isFirst {
		prediction = doubleEven(above)
	}
	v := uint64(uint32(prediction)+first) | uint64(uint32(prediction>>32)+second)<<32
	v &= lowBits
	binary.LittleEndian.PutUint64(b.dst[dst+b.stride:], v)
	if !isFirst || !b.isTop {
		v = (v + above) >> 1 & lowBits
	}
	binary.LittleEndian.PutUint64(b.dst[dst:], v)
}

// change adds the differences to two rows with four pixels.
//
// Parameters:
//   - dst: the index of the first pixel.
//   - first, second: the differences.
func (b *cellReader) change(dst int, first, second uint16) {
	for _, row := range [2][]byte{b.dst[dst:], b.dst[dst+b.stride:]} {
		v := binary.LittleEndian.Uint32(row)
		v = uint32(uint16(v)+first) | uint32(uint16(v>>16)+second)<<16
		binary.LittleEndian.PutUint32(row, v&(lowBits&0xffffffff))
	}
}

// changeWide adds the differences to two rows with eight pixels. The parameters are the same as for [cellReader.change].
func (b *cellReader) changeWide(dst int, first, second uint32) {
	for _, row := range [2][]byte{b.dst[dst:], b.dst[dst+b.stride:]} {
		v := binary.LittleEndian.Uint64(row)
		v = uint64(uint32(v)+first) | uint64(uint32(v>>32)+second)<<32
		binary.LittleEndian.PutUint64(row, v&lowBits)
	}
}
