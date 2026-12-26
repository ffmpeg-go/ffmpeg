// Types and vectors of the blocks
// Copyright (C) 2003-2004 The FFmpeg project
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

// Ported to Go from libavcodec/vp3.c in FFmpeg 9.1.

package vp3

import (
	"github.com/avsuite-go/ffmpeg/avcodec/picture"
	"github.com/avsuite-go/ffmpeg/internal/bitio"
)

// These are the values for a superblock, which is a square of 32x32 pixels in one plane. VP4 uses them for the macroblocks.
const (
	noBlocks = iota
	someBlocks
	allBlocks
)

// runs reads bits that the packet has as the numbers of equal bits.
type runs struct {
	*bitio.Reader
	bit      uint8
	count    int  // The number of equal bits in the current run.
	restarts bool // The packet has the value of the bit again after the longest run.
}

// newRuns prepares a list of bits.
//
// Parameters:
//   - r: the packet.
//   - restarts: refer to the type.
func newRuns(r *bitio.Reader, restarts bool) runs {
	return runs{Reader: r, bit: uint8(r.Bit()) ^ 1, restarts: restarts}
}

// next reads the next run.
func (s *runs) next() {
	const longest = 34 + 1<<12 - 1
	if s.restarts && s.count == longest {
		s.bit = uint8(s.Bit())
	} else {
		s.bit ^= 1
	}
	if s.count = int(s.VLC(superblockRuns)) + 1; s.count == 34 {
		s.count += int(s.Bits(12))
	}
}

// readSuperblocks reads the number of blocks in each superblock.
//
// Parameters:
//   - r: the packet.
//
// The result is true if there are superblocks with the value someBlocks.
func (d *decoder) readSuperblocks(r *bitio.Reader) (hasSome bool, err error) {
	superblocks := d.superblocks[:len(d.order)/16]
	some := 0
	list := newRuns(r, d.theora != 0)
	for at := 0; at < len(superblocks) && r.Left() > 0; at += list.count {
		if list.next(); list.count > len(superblocks)-at {
			return false, picture.Invalid("number of superblocks")
		}
		for i := range list.count {
			superblocks[at+i] = list.bit * someBlocks
		}
		some += int(list.bit) * list.count
	}
	if some == len(superblocks) {
		return true, nil
	}
	list = newRuns(r, d.theora != 0)
	at := 0
	for others := 0; others < len(superblocks)-some && r.Left() > 0; others += list.count {
		list.next()
		for left := list.count; left > 0; at++ {
			if at >= len(superblocks) {
				return false, picture.Invalid("number of superblocks")
			}
			if superblocks[at] == noBlocks {
				superblocks[at] = list.bit * allBlocks
				left--
			}
		}
	}
	return some > 0, nil
}

// readBlocks reads the list of the blocks that are in the packet. It puts their indexes in the field coded.
//
// Parameters:
//   - r: the packet.
func (d *decoder) readBlocks(r *bitio.Reader) error {
	if d.isKey {
		for i := range d.coded {
			d.coded[i] = d.inside[d.starts[i]:d.starts[i+1]]
		}
		d.codedList = append(d.codedList[:0], d.inside...)
		return nil
	}
	hasSome, err := d.readSuperblocks(r)
	if err != nil {
		return err
	}
	bit, count := uint8(0), 0
	if hasSome {
		bit = uint8(r.Bit()) ^ 1
	}
	list, superblock, lumaBlocks := d.codedList[:0], 0, 0
	for i := range d.planes {
		columns, rows := d.planes[i].size(32)
		start, end := len(list), superblock+columns*rows
		for ; superblock < end && r.Left() > 0; superblock++ {
			if r.Left() < lumaBlocks>>2 {
				return picture.Invalid("size of the packet")
			}
			for _, block := range d.order[16*superblock:][:16] {
				if block < 0 {
					continue
				}
				isCoded := d.superblocks[superblock]
				if isCoded == someBlocks {
					if count == 0 {
						bit ^= 1
						count = int(r.VLC(blockRuns)) + 1
					}
					count--
					isCoded = bit
				}
				if isCoded != 0 {
					list = append(list, block) // The type stays zero, which is the correct one if there is no other information.
				} else {
					d.kinds[block] = kindCopy
				}
			}
		}
		superblock = end
		d.coded[i] = list[start:]
		if i == 0 {
			lumaBlocks = len(list)
		}
	}
	d.codedList = list
	return nil
}

// eachMacroblock calls a function for all macroblocks in the sequence of the packet.
//
// Parameters:
//   - r: the packet. The method stops with an error if it ends.
//   - read: the function. It gets the position of the macroblock.
func (d *decoder) eachMacroblock(r *bitio.Reader, read func(x, y int)) error {
	luma := &d.planes[0]
	columns, rows := luma.size(16)
	superColumns, superRows := luma.size(32)
	for i := range superColumns * superRows {
		if r.Left() <= 0 {
			return picture.Invalid("size of the packet")
		}
		for j := range 4 {
			x, y := i%superColumns*2+j>>1, i/superColumns*2+(j>>1+j)&1
			if x < columns && y < rows {
				read(x, y)
			}
		}
	}
	return nil
}

// blocksOf returns the size of a macroblock in blocks, and the index of its first block in the plane.
//
// Parameters:
//   - x, y: the position of the macroblock.
func (p *plane) blocksOf(x, y int) (columns, rows, first int) {
	columns, rows = 2>>p.shiftX, 2>>p.shiftY
	return columns, rows, y*rows*p.columns + x*columns
}

// setKind sets the type of the blocks of a macroblock that are in the packet.
//
// Parameters:
//   - x, y: the position of the macroblock.
//   - kind: the type.
func (d *decoder) setKind(x, y int, kind uint8) {
	for i := range d.planes {
		p := &d.planes[i]
		columns, rows, first := p.blocksOf(x, y)
		for row := range rows {
			for column := range columns {
				if k := &d.kinds[p.first+first+row*p.columns+column]; *k != kindCopy {
					*k = kind
				}
			}
		}
	}
}

// readKinds reads the types of the macroblocks.
//
// Parameters:
//   - r: the packet.
func (d *decoder) readKinds(r *bitio.Reader) error {
	if d.isKey {
		for i := range d.kinds {
			d.kinds[i] = kindInside
		}
		return nil
	}
	sequence := int(r.Bits(3))
	var kinds [kindCopy]uint8 // The type for each code. The first type is the default.
	if sequence == 0 {
		for kind := range kinds {
			kinds[r.Bits(3)] = uint8(kind)
		}
	} else if sequence <= len(kindSequences) {
		kinds = kindSequences[sequence-1]
	}
	return d.eachMacroblock(r, func(x, y int) {
		luma := &d.planes[0]
		macroblock := &d.macroblocks[y*(luma.columns/2)+x]
		top := d.kinds[2*y*luma.columns+2*x:][:luma.columns+2]
		if top[0] == kindCopy && top[1] == kindCopy && top[luma.columns] == kindCopy && top[luma.columns+1] == kindCopy {
			*macroblock = kindStill // There is no type in the packet if it has no luma.
			return
		}
		if sequence <= len(kindSequences) {
			*macroblock = kinds[r.VLC(kindCodes)]
		} else {
			*macroblock = uint8(r.Bits(3))
		}
		d.setKind(x, y, *macroblock)
	})
}

// alternate returns a number of the sequence 0, 0, 1, -1, 2, -2 and so on.
//
// Parameters:
//   - i: the index.
func alternate(i int32) int8 {
	if i&1 != 0 {
		return int8(-(i >> 1))
	}
	return int8(i >> 1)
}

// vectorReader reads the vectors of a frame.
type vectorReader struct {
	*bitio.Reader
	isVP4      bool
	isFixed    bool // The numbers in the vectors have 6 bits each.
	last       vector
	secondLast vector
	lastGolden vector // The last vector for the golden frame in VP4.
}

// vector reads a vector.
//
// Parameters:
//   - last: the last vector, which selects the tables of VP4.
func (r *vectorReader) vector(last vector) vector {
	switch {
	case r.isVP4:
		return vector{readVector4(r.Reader, 0, last.x), readVector4(r.Reader, 1, last.y)}
	case r.isFixed:
		x := alternate(int32(r.Bits(6)))
		return vector{x, alternate(int32(r.Bits(6)))}
	}
	x := alternate(r.VLC(vectorCodes) + 1)
	return vector{x, alternate(r.VLC(vectorCodes) + 1)}
}

// readVectors reads the vectors of the macroblocks.
//
// Parameters:
//   - r: the packet.
func (d *decoder) readVectors(r *bitio.Reader) error {
	if d.isKey {
		return nil
	}
	reader := vectorReader{Reader: r, isVP4: d.version >= firstVP4}
	if !reader.isVP4 {
		reader.isFixed = r.Flag()
	}
	luma := &d.planes[0]
	return d.eachMacroblock(r, func(x, y int) {
		var all [4]vector // For each block of luma.
		first := 2*y*luma.columns + 2*x
		kind := d.macroblocks[y*(luma.columns/2)+x]
		if kind == kindFour {
			reader.secondLast = reader.last
			for i := range all {
				if d.kinds[first+i>>1*luma.columns+i&1] != kindCopy {
					all[i] = reader.vector(reader.secondLast)
					reader.last = all[i]
				}
			}
		} else {
			v := reader.vectorOf(kind)
			all = [4]vector{v, v, v, v}
		}
		for i, v := range all {
			d.vectors[0][first+i>>1*luma.columns+i&1] = v
		}
		d.setChromaVectors(x, y, &all)
	})
}

// vectorOf returns the vector of a macroblock that has only one.
//
// Parameters:
//   - kind: the type of the macroblock.
func (r *vectorReader) vectorOf(kind uint8) (v vector) {
	switch kind {
	case kindGoldenDelta:
		v = r.vector(r.lastGolden)
		r.lastGolden = v
	case kindDelta:
		v = r.vector(r.last)
		r.last, r.secondLast = v, r.last
	case kindLast:
		v = r.last
	case kindSecondLast:
		v = r.secondLast
		r.last, r.secondLast = v, r.last
	}
	return v
}

// setChromaVectors calculates the vectors of the chroma in a macroblock.
//
// Parameters:
//   - x, y: the position of the macroblock.
//   - luma: the vectors of the luma.
func (d *decoder) setChromaVectors(x, y int, luma *[4]vector) {
	p := &d.planes[1]
	columns, rows, first := p.blocksOf(x, y)
	for i := range columns * rows {
		column, row := i%columns, i/columns
		// Add the vectors of the luma blocks at the same position.
		sumX, sumY := 0, 0
		for j := range 1 << p.shiftX << p.shiftY {
			v := luma[column+j&p.shiftX+2*(row+j>>p.shiftX)]
			sumX += int(v.x)
			sumY += int(v.y)
		}
		shift := p.shiftX + p.shiftY
		v := vector{divide(sumX, shift), divide(sumY, shift)}
		if d.version <= firstVP4 {
			// The planes are smaller. The result keeps the last bit, thus it is a half if the vector is between two pixels.
			if p.shiftX != 0 {
				v.x = halve(v.x)
			}
			if p.shiftY != 0 {
				v.y = halve(v.y)
			}
		}
		d.vectors[1][first+row*p.columns+column] = v
	}
}

// divide divides a number by a power of 2, and rounds it to the nearest integer. It rounds halves away from zero.
//
// Parameters:
//   - v: the number.
//   - shift: the base-2 logarithm of the divisor.
func divide(v, shift int) int8 {
	round := 1 << shift >> 1
	if v < 0 {
		return int8(-((-v + round) >> shift))
	}
	return int8((v + round) >> shift)
}

// halve divides a number of a vector by 2. An odd number gives an odd result.
//
// Parameters:
//   - v: the number.
func halve(v int8) int8 { return v>>1 | v&1 }

// readChoices reads which one of the quantizers each block uses.
//
// Parameters:
//   - r: the packet.
func (d *decoder) readChoices(r *bitio.Reader) error {
	left := len(d.codedList) // The number of blocks that can have a larger index.
	for choice := range d.quantizerCount - 1 {
		if left <= 0 {
			break
		}
		at, total, used := 0, 0, 0
		list := newRuns(r, true)
		for {
			list.next()
			total += list.count
			if list.bit == 0 {
				used += list.count
			}
			for i := list.count; i > 0; at++ {
				if at >= len(d.codedList) {
					return picture.Invalid("number of blocks for a quantizer")
				}
				if c := &d.choices[d.codedList[at]]; *c == uint8(choice) {
					*c += list.bit
					i--
				}
			}
			if total >= left || r.Left() <= 0 {
				break
			}
		}
		left -= used
	}
	return nil
}
