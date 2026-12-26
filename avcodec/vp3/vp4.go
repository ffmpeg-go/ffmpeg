// Blocks and coefficients of VP4
// Copyright (C) 2003-2004 The FFmpeg project
// Copyright (C) 2019 Peter Ross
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
	"math/bits"

	"github.com/avsuite-go/ffmpeg/avcodec/blocks"
	"github.com/avsuite-go/ffmpeg/avcodec/picture"
	"github.com/avsuite-go/ffmpeg/internal/bitio"
)

// readCount4 reads a number of macroblocks. The code is a sequence of ones and a zero, and then the lower bits of the number. Each
// group of nine ones adds 256.
//
// Parameters:
//   - r: the packet.
//   - most: the method stops if the number is larger.
func readCount4(r *bitio.Reader, most int) int {
	count := 1
	for r.Peek(9) == 1<<9-1 {
		r.Skip(9)
		if count += 256; count > most {
			return count
		}
	}
	ones := bits.LeadingZeros32(^(r.Peek(9) << 23)) // From 0 to 8.
	if r.Skip(min(ones+1, 9)); ones == 0 {
		return count
	}
	size := ones - 1
	return count + 1<<size + int(r.Bits(size))
}

// readPatterns finds the blocks that are in the packet.
//
// Parameters:
//   - r: the packet.
func (d *decoder) readPatterns(r *bitio.Reader) error {
	if d.isKey {
		return nil
	}
	list := d.superblocks[:0]
	for i := range d.planes {
		columns, rows := d.planes[i].size(16)
		list = list[:len(list)+columns*rows]
	}
	if err := readMacroblocks4(r, list); err != nil {
		return err
	}
	table := uint8(0)
	for i := range d.planes {
		p := &d.planes[i]
		columns, rows := p.size(16)
		superColumns, superRows := p.size(32)
		for j := range superColumns * superRows * 4 {
			x, y := j/4%superColumns*2+j>>1&1, j/4/superColumns*2+(j>>1^j)&1
			if x >= columns || y >= rows {
				continue
			}
			pattern := uint8(0)
			switch list[0] {
			case allBlocks:
				pattern = 0xF
			case someBlocks:
				symbol := r.VLC(patternTables[table])
				table = nextPatternTable[symbol]
				pattern = uint8(symbol) + 1
			}
			list = list[1:]
			for k := range 4 {
				blockX, blockY := 2*x+k&1, 2*y+k>>1
				if blockX < p.columns && blockY < p.rows && pattern&(8>>k) == 0 {
					d.kinds[p.first+blockY*p.columns+blockX] = kindCopy
				}
			}
		}
	}
	return nil
}

// readMacroblocks4 reads the number of blocks in each macroblock.
//
// Parameters:
//   - r: the packet.
//   - list: gets noBlocks, someBlocks or allBlocks for each macroblock.
func readMacroblocks4(r *bitio.Reader, list []uint8) error {
	errCount := picture.Invalid("number of macroblocks")
	hasOthers := false
	bit := uint8(r.Bit())
	for at := 0; at < len(list); bit ^= 1 {
		if r.Left() <= 0 {
			return errCount
		}
		count := readCount4(r, len(list))
		if count > len(list)-at {
			return errCount
		}
		for i := range count {
			list[at+i] = bit * allBlocks
		}
		at += count
		// FFmpeg examines the bit of the next run, also if there is none.
		hasOthers = hasOthers || bit == 0
	}
	if !hasOthers {
		return nil
	}
	if r.Left() <= 0 {
		return errCount
	}
	bit = uint8(r.Bit())
	count := readCount4(r, len(list))
	for i := range list {
		if list[i] != noBlocks {
			continue
		}
		if count == 0 {
			bit ^= 1
			count = readCount4(r, len(list))
		}
		list[i] = bit * someBlocks
		count--
	}
	if count != 0 {
		return errCount
	}
	return nil
}

// readVector4 reads a number of a vector.
//
// Parameters:
//   - r: the packet.
//   - direction: 0 for the horizontal number, and 1 for the vertical one.
//   - last: the last number in this direction. It selects the table, and the sign of the result.
func readVector4(r *bitio.Reader, direction int, last int8) int8 {
	size := int(max(last, -last))
	table := min(bits.Len(uint(size)), 5)
	if size >= 24 {
		table++ // The numbers from 16 to 31 have two tables.
	}
	v := int8(r.VLC(vectorTables[direction][table]) - 31)
	if last < 0 {
		return -v
	}
	return v
}

// readBlock4 reads the tokens of a block.
//
// Parameters:
//   - r: the packet.
//   - codes: the codes of the tokens for each coefficient.
//   - plane: the number of the plane.
//   - ends: the number of blocks that end at each coefficient before it has another token.
//   - block: the index of the block.
func (d *decoder) readBlock4(r *bitio.Reader, codes *[64]*bitio.VLC, plane int, ends *[64]int, block int) error {
	add := func(i int, token int16) {
		d.tokens[d.next[plane][i]] = token
		d.next[plane][i]++
	}
	for i := 0; i < 64; i++ {
		if ends[i] != 0 {
			add(i, tokenEnd)
			ends[i]--
			return nil
		}
		if r.Left() < 1 {
			return picture.Invalid("size of the packet")
		}
		token := r.VLC(codes[i])
		if token < 0 {
			return picture.Invalid("token")
		}
		if token < int32(len(endTokens)) {
			ends[i] = readEnds(r, token) - 1
			add(i, tokenEnd)
			return nil
		}
		value, zeros := readCoefficient(r, token)
		if zeros == 0 {
			if i == 0 {
				d.means[block] = value
			}
			add(i, packOne(value))
			continue
		}
		zeros = min(zeros, 64-i)
		add(i, packZeros(value, zeros))
		i += zeros
	}
	return nil
}

// startTokens4 sets the position of each plane and coefficient in the list of tokens. In VP4, the number of tokens is not known before
// the decoder reads them. Thus each part has sufficient space for all blocks.
func (d *decoder) startTokens4() {
	at := 0
	for i := range d.next {
		for j := range d.next[i] {
			d.next[i][j] = at
			at += d.planes[i].columns * d.planes[i].rows
		}
	}
}

// readTokens4 reads the coefficients of a VP4 frame.
//
// Parameters:
//   - r: the packet.
func (d *decoder) readTokens4(r *bitio.Reader) error {
	if r.Left() < 16 {
		return picture.Invalid("size of the packet")
	}
	firstLuma, firstChroma := d.settings.codes[r.Bits(4)], d.settings.codes[r.Bits(4)]
	lumas, chromas := d.settings.tables(int(r.Bits(4))), d.settings.tables(int(r.Bits(4)))
	lumas[0], chromas[0] = firstLuma, firstChroma
	d.startTokens4()
	clear(d.isRead)
	var last [references]int16
	for plane, codes := range [3]*[64]*bitio.VLC{&lumas, &chromas, &chromas} {
		var ends [64]int
		p := &d.planes[plane]
		for _, block := range d.inside[d.starts[plane]:d.starts[plane+1]] {
			reference := kindReferences[d.kinds[block]]
			if reference == noReference {
				continue
			}
			if err := d.readBlock4(r, codes, plane, &ends, int(block)); err != nil {
				return err
			}
			d.means[block] += d.predictMean4(p, int(block), reference, last[reference])
			last[reference] = d.means[block]
			d.isRead[block] = true
		}
	}
	d.startTokens4()
	return nil
}

// predictMean4 returns the prediction of a first coefficient in VP4. It is the average of two adjacent blocks with the same reference.
//
// Parameters:
//   - p: the plane.
//   - block: the index of the block.
//   - reference: the reference of the block.
//   - last: the result if there are no two such blocks.
func (d *decoder) predictMean4(p *plane, block int, reference uint8, last int16) int16 {
	at := block - p.first
	x, y := at%p.columns, at/p.columns
	hasLeft, left := x > 0, block-1
	if x == 0 && y >= 4 && p.columns%4 == 0 {
		// The codec does not clear its list at the start of a row of superblocks. Thus the last block of the row above is at the left.
		hasLeft, left = true, block-4*p.columns+p.columns-1
	}
	sum, count := 0, 0
	for _, near := range [...]struct {
		exists bool
		block  int
	}{{y > 0, block - p.columns}, {y+1 < p.rows, block + p.columns}, {hasLeft, left}, {x+1 < p.columns, block + 1}} {
		if near.exists && d.isRead[near.block] && kindReferences[d.kinds[near.block]] == reference {
			sum += int(d.means[near.block])
			if count++; count == 2 {
				return int16(sum / 2)
			}
		}
	}
	return last
}

// filterReference4 copies the pixels of a reference for one block, and filters the edges of the blocks in it. VP4 does this because its
// frames have no filter. The result is nil if there is no such edge.
//
// Parameters:
//   - source: the plane of the reference.
//   - v: the vector before the division for the chroma.
//   - isChroma: the plane has a part of the size of the luma.
//   - x, y: the position of the block.
//   - sourceX, sourceY: the position in the reference.
//   - spare: gets the pixels.
func (d *decoder) filterReference4(source *blocks.Plane, v vector, isChroma bool, x, y, sourceX, sourceY int, spare []byte) []byte {
	const side = 12 // The number of columns and rows that the codec filters. The first ones are 1 before the block.
	parts, size := 2, 16
	if isChroma {
		parts, size = 4, 8
	}
	vectorX, vectorY := int(v.x), int(v.y)
	x, y = x+vectorX/parts, y+vectorY/parts
	fractionX, fractionY := vectorX&(parts-1), vectorY&(parts-1)
	edgeX, edgeY, count := 0, 0, side
	if fractionX != 0 || fractionY != 0 {
		x, y = x-1, y-1
		if fractionX != 0 && vectorX < 0 {
			x--
		}
		if fractionY != 0 && vectorY < 0 {
			y--
		}
		if x+size < 0 || x+size >= source.Width || y+size < 0 || y+size >= source.Height {
			return nil
		}
		edgeX, edgeY = -(x+2)&7+2, -(y+2)&7+2
		if edgeX > 8+fractionX {
			edgeX = 0
		}
		if edgeY > 8+fractionY {
			edgeY = 0
		}
	} else {
		if edgeX, edgeY = -x&7, -y&7; edgeX == 0 && edgeY == 0 {
			return nil
		}
		if edgeX != 0 {
			edgeX++
		}
		if edgeY != 0 {
			edgeY++
		}
		count = 8
	}
	stride := source.Stride
	pixels, pixelStride := source.Block(sourceX-1, sourceY-1, side, side, spare, stride)
	if &pixels[0] != &spare[0] {
		blocks.CopyBlock(spare, pixels, stride, pixelStride, side, side)
	}
	first := 0 // The filter without fractions starts at the block.
	if count == 8 {
		first = 1
	}
	if edgeX != 0 {
		blocks.FilterEdge(spare[first*stride+edgeX-2:], 1, stride, count, d.limit)
	}
	if edgeY != 0 {
		blocks.FilterEdge(spare[(edgeY-2)*stride+first:], stride, 1, count, d.limit)
	}
	return spare[stride+1:]
}
