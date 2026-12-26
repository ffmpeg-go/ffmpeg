// The packets of JPEG 2000
// Copyright (c) 2007 Kamil Nowosad
// Copyright (c) 2013 Nicolas Bertrand <nicoinattendu@gmail.com>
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

// Ported to Go from libavcodec/jpeg2000dec.c in FFmpeg 9.1.

package jpeg2000

import (
	"encoding/binary"
	"math/bits"

	"github.com/avsuite-go/ffmpeg/avcodec/picture"
	"github.com/avsuite-go/ffmpeg/internal/bitio"
)

// These are the sequences of the packets. The letters are for the layer, the resolution level, the component and the position.
const (
	orderLRCP = iota
	orderRLCP
	orderRPCL
	orderPCRL
	orderCPRL
)

const (
	mostPasses      = 100 // A code block has fewer passes than this.
	mostParts       = 32  // The most parts of a tile.
	allLevels       = 33  // The end of the levels if there is no progression.
	passesCoded     = 10  // The passes before the first one that has no arithmetic code. Refer to styleBypass.
	packetStart     = 0xFF910004
	packetStartSize = 6
)

// A progression selects a group of packets and their sequence. The last levels, components and layers are not in the group.
type progression struct {
	firstLevel, lastLevel         int
	firstComponent, lastComponent int
	lastLayer                     int
	order                         uint8
}

// A tilePart is a part of the compressed data of a tile.
type tilePart struct {
	end     int         // The position of the end in the packet of the stream.
	headers bitio.Bytes // The packet headers, if they are in the main header.
	data    bitio.Bytes
}

// A tile is a rectangular part of the picture.
type tile struct {
	parameters
	area
	components []component
	parts      [mostParts]tilePart
	part       int         // The part of the last header.
	hasHeaders bool        // The packet headers are not in the parts.
	headerData []byte      // The packet headers in the first part.
	headers    bitio.Bytes // The part of headerData that remains.
	isFailed   bool        // The tile stays black.
}

// A packetReader reads the packets of a tile.
type packetReader struct {
	p    *decoder
	tile *tile
	part int // The index of the current part.
	bits headerBits
	data bitio.Bytes
}

// readPackets reads the data of all code blocks of a tile.
//
// Parameters:
//   - t: the tile.
func (d *decoder) readPackets(t *tile) error {
	r := packetReader{p: d, tile: t}
	r.bits = headerBits{Bytes: &r.data, left: 8}
	c := &t.codings[0]
	if len(t.order) == 0 {
		return r.read(&progression{lastLevel: allLevels, lastComponent: len(t.components), lastLayer: int(c.layers), order: c.order})
	}
	for _, p := range t.order {
		p.lastLayer = min(p.lastLayer, int(c.layers))
		if err := r.read(&p); err != nil {
			return err
		}
	}
	return nil
}

// read reads the packets of a progression.
//
// Parameters:
//   - p: the progression.
func (r *packetReader) read(p *progression) error {
	switch p.order {
	case orderLRCP:
		for layer := range p.lastLayer {
			for l := p.firstLevel; l < p.lastLevel; l++ {
				if err := r.readLevel(p, l, layer); err != nil {
					return err
				}
			}
		}
	case orderRLCP:
		for l := p.firstLevel; l < p.lastLevel; l++ {
			for layer := range p.lastLayer {
				if err := r.readLevel(p, l, layer); err != nil {
					return err
				}
			}
		}
	case orderRPCL:
		for l := p.firstLevel; l < p.lastLevel; l++ {
			if found, err := r.readPositions(p, l, l+1, p.firstComponent, p.lastComponent); err != nil || !found {
				return err
			}
		}
	case orderPCRL:
		_, err := r.readPositions(p, p.firstLevel, p.lastLevel, p.firstComponent, p.lastComponent)
		return err
	case orderCPRL:
		for c := p.firstComponent; c < p.lastComponent; c++ {
			if _, err := r.readPositions(p, p.firstLevel, p.lastLevel, c, c+1); err != nil {
				return err
			}
		}
	}
	return nil
}

// readLevel reads the packets of all components for a layer and a resolution level.
//
// Parameters:
//   - p: the progression.
//   - level: the resolution level.
//   - layer: the layer.
func (r *packetReader) readLevel(p *progression, level, layer int) error {
	for i := p.firstComponent; i < p.lastComponent; i++ {
		if level >= len(r.tile.components[i].levels) {
			continue
		}
		l := &r.tile.components[i].levels[level]
		for j := range l.columns * l.rows {
			if err := r.readPacket(i, level, j, layer); err != nil {
				return err
			}
		}
	}
	return nil
}

// readPositions reads the packets in the sequence of their positions in the picture. For each position, the sequence is the
// component, the level and the layer.
//
// Parameters:
//   - p: the progression.
//   - firstLevel, lastLevel, firstComponent, lastComponent: the packets to read.
//
// The result is false if there was no packet.
func (r *packetReader) readPositions(p *progression, firstLevel, lastLevel, firstComponent, lastComponent int) (found bool, err error) {
	const mostStep = 30
	t := r.tile
	// The distance of two positions is the smallest distance of two precincts.
	stepX, stepY := 32, 32
	hasLevels := false
	for i := firstComponent; i < lastComponent; i++ {
		levels := t.components[i].levels
		for j := firstLevel; j < min(lastLevel, len(levels)); j++ {
			stepX = min(stepX, levels[j].precinctWidth+len(levels)-1-j)
			stepY = min(stepY, levels[j].precinctHeight+len(levels)-1-j)
			hasLevels = true
		}
	}
	if p.order == orderRPCL {
		stepX, stepY = min(stepX, mostStep), min(stepY, mostStep)
	} else if p.order == orderCPRL && !hasLevels {
		return false, nil
	} else if stepX > mostStep || stepY > mostStep {
		return false, picture.Unsupported("distance of the precincts")
	}
	stepX, stepY = 1<<stepX, 1<<stepY
	for y := t.top; y < t.bottom; y = (y/stepY + 1) * stepY {
		for x := t.left; x < t.right; x = (x/stepX + 1) * stepX {
			for i := firstComponent; i < lastComponent; i++ {
				for j := firstLevel; j < min(lastLevel, len(t.components[i].levels)); j++ {
					index, starts := r.precinctAt(p.order, i, j, x, y)
					found = found || starts
					if index < 0 {
						continue
					}
					for layer := range p.lastLayer {
						if err := r.readPacket(i, j, index, layer); err != nil {
							return true, err
						}
					}
				}
			}
		}
	}
	return found, nil
}

// precinctAt finds the precinct that starts at a position.
//
// Parameters:
//   - order: the sequence of the packets.
//   - c, l: the component and the resolution level.
//   - x, y: the position in the picture.
//
// The index is negative if there is no such precinct. The second result is true if the position can be the start of a precinct.
func (r *packetReader) precinctAt(order uint8, c, l, x, y int) (index int, starts bool) {
	t, p := r.tile, &r.tile.components[c]
	v := &p.levels[l]
	divisions := len(p.levels) - 1 - l
	scaleX, scaleY := r.p.scales[c].x, r.p.scales[c].y
	var column, row int
	if order == orderCPRL {
		// FFmpeg uses a simpler condition for this sequence.
		x0, y0 := x/scaleX, y/scaleY
		if y0&(1<<(v.precinctHeight+divisions)-1) != 0 && y != t.top || x0&(1<<(v.precinctWidth+divisions)-1) != 0 && x != t.left {
			return -1, false
		}
		column, row = shiftUp(x0, divisions), shiftUp(y0, divisions)
	} else {
		if !isStart(y, t.top, scaleY, divisions, v.precinctHeight) || !isStart(x, t.left, scaleX, divisions, v.precinctWidth) {
			return -1, false
		}
		column, row = divideUp(x, scaleX<<divisions), divideUp(y, scaleY<<divisions)
	}
	column = column>>v.precinctWidth - shiftUp(p.full.left, divisions)>>v.precinctWidth
	row = row>>v.precinctHeight - shiftUp(p.full.top, divisions)>>v.precinctHeight
	if uint(column) >= uint(v.columns) || uint(row) >= uint(v.rows) {
		return -1, true
	}
	return row*v.columns + column, true
}

// isStart tells if a precinct starts at a position. The parameters are for one direction.
//
// Parameters:
//   - at: the position in the picture.
//   - start: the start of the tile.
//   - scale: the subsampling of the component.
//   - divisions: the base-2 logarithm of the scale of the resolution level.
//   - size: the base-2 logarithm of the size of the precinct.
func isStart(at, start, scale, divisions, size int) bool {
	return at%(scale<<(size+divisions)) == 0 || at == start && divideUp(start, scale<<divisions)<<divisions&(1<<(size+divisions)-1) != 0
}

// selectData goes to the data in the current part. If there is no more data in the part, it goes to the next one.
//
// Parameters:
//   - flags: refer to hasPrecincts.
func (r *packetReader) selectData(flags uint8) {
	r.data = r.tile.parts[r.part].data
	for r.data.Left() == 0 && r.part < mostParts-1 {
		r.part++
		r.data = r.tile.parts[r.part].data
	}
	if rest := r.data.Rest(); flags&hasPacketStarts != 0 && len(rest) >= 4 && binary.BigEndian.Uint32(rest) == packetStart {
		r.data.Skip(packetStartSize)
	}
}

// selectHeader goes to the next packet header.
//
// Parameters:
//   - flags: refer to hasPrecincts.
func (r *packetReader) selectHeader(flags uint8) {
	switch t := r.tile; {
	case r.p.hasHeaders:
		if r.data = t.parts[r.part].headers; r.data.Left() == 0 && r.part < mostParts-1 {
			r.part++
			r.data = t.parts[r.part].data
		}
	case t.hasHeaders:
		r.data = t.headers
	default:
		r.selectData(flags)
	}
}

// endHeader goes from the end of a packet header to the data of the packet.
//
// Parameters:
//   - flags: refer to hasPrecincts.
func (r *packetReader) endHeader(flags uint8) {
	r.bits.end()
	if rest := r.data.Rest(); flags&hasHeaderEnds != 0 && len(rest) >= 2 && rest[0] == 0xFF && rest[1] == 0x92 {
		r.data.Skip(2)
	}
	switch t := r.tile; {
	case r.p.hasHeaders:
		t.parts[r.part].headers = r.data
		r.selectData(flags)
	case t.hasHeaders:
		t.headers = r.data
		r.selectData(flags)
	}
}

// readPacket reads a packet.
//
// Parameters:
//   - componentIndex, levelIndex, precinctIndex, layer: the position of the packet.
func (r *packetReader) readPacket(componentIndex, levelIndex, precinctIndex, layer int) error {
	p := &r.tile.components[componentIndex]
	c, q := &r.tile.codings[componentIndex], &r.tile.quantizers[componentIndex]
	bands := p.levels[levelIndex].bands
	if first := &bands[0].precincts[precinctIndex]; layer < first.layers {
		return nil
	} else {
		first.layers = layer + 1
	}
	r.selectHeader(c.flags)
	hasData := r.bits.bit() != 0
	if hasData {
		for i := range bands {
			if bands[i].isEmpty() {
				continue
			}
			// FFmpeg always uses the region of interest of the first component.
			planes := int(q.exponents[bandIndex(levelIndex)+i]) + q.guardBits - 1 + r.tile.components[0].shift
			if err := r.readBlockHeaders(&bands[i].precincts[precinctIndex], c, planes, layer); err != nil {
				return err
			}
		}
	}
	r.endHeader(c.flags)
	if hasData {
		for i := range bands {
			for j := range bands[i].precincts[precinctIndex].blocks {
				if err := r.readBlock(&bands[i].precincts[precinctIndex].blocks[j]); err != nil {
					return err
				}
			}
		}
	}
	r.tile.parts[r.part].data = r.data
	return nil
}

// readBlockHeaders reads the headers of all code blocks of a precinct.
//
// Parameters:
//   - p: the precinct.
//   - c: the coding parameters.
//   - planes: the number of bit planes, with the ones that are always zero.
//   - layer: the layer.
func (r *packetReader) readBlockHeaders(p *precinct, c *coding, planes, layer int) error {
	const mostPlanes, mostZeros = 30, 100
	for i := range p.blocks {
		b := &p.blocks[i]
		var hasData bool
		if b.isIncluded {
			hasData = r.bits.bit() != 0
		} else {
			b.style = c.style
			b.mayBeEmpty = b.mayBeEmpty || c.style >= styleFast
			if layer > 0 {
				r.bits.tagValue(p.included, i, 1)
			}
			if hasData = r.bits.tagValue(p.included, i, layer+1) == layer; hasData {
				b.zeroPlanes = r.bits.tagValue(p.zeros, i, mostZeros)
				if v := planes - b.zeroPlanes; v < 0 || v > mostPlanes {
					return picture.Invalid("number of bit planes")
				}
				b.isIncluded = true
			}
		}
		if hasData {
			if err := r.readSizes(b); err != nil {
				return err
			}
		}
	}
	return nil
}

// log2 returns the base-2 logarithm of a number, or zero for zero.
//
// Parameters:
//   - v: the number.
func log2(v int) int { return bits.Len(uint(v|1)) - 1 }

// readSizes reads the number of passes and the size of the segments that a packet adds to a code block.
//
// Parameters:
//   - b: the code block.
func (r *packetReader) readSizes(b *codeBlock) error {
	const mostSizeBits = 16
	count := r.bits.passes()
	if b.passes+count >= mostPasses {
		return picture.Unsupported("number of passes")
	}
	b.lengthBits += r.bits.ones()
	if b.lengthBits+log2(count) > mostSizeBits {
		return picture.Unsupported("size of a code block")
	}
	b.newSizes = b.newSizes[:0]
	b.newSegments = 0
	if b.style&styleFast == 0 {
		for i := range count {
			if segmentEnd(b.style, b.passes+i) != endNone {
				b.newSegments++
			}
		}
	}

	// next is the number of passes in the next segment, if more than one pass remains.
	var used, next int
	isBypass := false
	switch {
	case b.mayBeEmpty:
		used = r.readFirstSizes(b, count)
		next = 2
	case b.style&styleFast != 0:
		if position := b.passes % 3; position == 0 {
			used, next = 1, 2
		} else {
			used, next = 1, 1
			if count > 1 {
				used = 3 - position
			}
		}
		b.fastSizes[1] += r.addSize(b, used, log2(used))
	case b.style&(styleTerminate|styleBypass) == 0:
		used = count
		r.addSize(b, used, log2(used))
	case b.style&styleTerminate != 0:
		used, next = 1, 1
		r.addSize(b, used, 0)
	default:
		isBypass = true
		switch position := (b.passes - passesCoded) % 3; {
		case b.passes < passesCoded:
			used, next = min(passesCoded-b.passes, count), 2
		case position < 2:
			used, next = 1, 1
			if count > 1 {
				used = 2 - position
			}
		default:
			used, next = 1, 2
		}
		r.addSize(b, used, log2(used))
	}

	isFast := b.style&styleFast != 0 && !b.mayBeEmpty
	for count -= used; count > 0; count -= used {
		used = 1
		if isFast || isBypass {
			if count > 1 {
				used = next
			}
			next = 3 - next
		}
		size := r.addSize(b, used, log2(used))
		if isFast {
			b.fastSizes[1] += size
		}
	}
	return nil
}

// addSize reads the size of a segment.
//
// Parameters:
//   - b: the code block.
//   - passes: the number of passes in the segment.
//   - more: the number of bits of the size in addition to the usual ones of the block.
func (r *packetReader) addSize(b *codeBlock, passes, more int) int {
	size := r.bits.bits(b.lengthBits + more)
	b.passes += passes
	b.newSizes = append(b.newSizes, uint16(size))
	return size
}

// readFirstSizes reads the size of the first segment of a block that can have the coder of part 15. The function also finds the
// type of the block. The first passes can be empty, because they only show the number of bit planes that are zero.
//
// Parameters:
//   - b: the code block.
//   - count: the number of passes in the packet.
//
// The result is the number of passes in the segment.
func (r *packetReader) readFirstSizes(b *codeBlock, count int) (used int) {
	isMixed := b.style&styleMixed != 0
	used = count - (b.passes+count-1)%3 // These passes end with a cleanup pass.
	size := 0
	if used < 1 {
		// There is no cleanup pass for part 15.
		used = count
		if size = r.bits.bits(b.lengthBits + log2(used)); size != 0 && isMixed {
			b.mayBeEmpty = false
			b.style &^= styleFast
		}
	} else {
		width := b.lengthBits + log2(used)
		size = r.bits.bits(width)
		switch isFirst := !isMixed || b.lengthBits > 3 && size > 1 && size>>(width-1) == 0; {
		case size != 0 && isFirst:
			b.mayBeEmpty = false
			b.fastSizes[0] = size
		default:
			// The block is an original one, or all its passes are empty. The number of bits then depends on all passes.
			more := log2(count) - log2(used)
			used = count
			size = size<<more | r.bits.bits(more)
			if size != 0 && isMixed {
				b.mayBeEmpty = false
				b.style &^= styleFast
			}
		}
	}
	b.passes += used
	b.newSizes = append(b.newSizes, uint16(size))
	return used
}

// readBlock reads the data that a packet adds to a code block.
//
// Parameters:
//   - b: the code block.
func (r *packetReader) readBlock(b *codeBlock) error {
	for _, size := range b.newSizes {
		if r.data.Left() < int(size) {
			return picture.Invalid("size of a code block")
		}
		// The position has only 16 bits, as in FFmpeg.
		b.data = append(b.data[:b.length], r.data.Next(int(size))...)
		b.length += size
		if b.newSegments > 0 {
			b.newSegments--
			b.data = append(b.data[:b.length], 0xFF, 0xFF)
			b.length += 2
			b.starts = append(b.starts, int(b.length))
		}
	}
	b.newSizes = b.newSizes[:0]
	return nil
}

// These are the types of the end of a segment.
const (
	endNone  = iota
	endCoded // The next pass has an arithmetic code.
	endRaw   // The next pass has no arithmetic code.
)

// segmentEnd tells if a segment ends after a pass.
//
// Parameters:
//   - style: the style of the code block.
//   - pass: the number of the pass.
func segmentEnd(style uint8, pass int) int {
	if style&styleBypass != 0 {
		isLate := pass >= 9
		switch {
		case pass%3 == 0 && isLate:
			return endRaw
		case pass%3 == 2 && isLate:
			return endCoded
		case style&styleTerminate != 0 && isLate:
			return endRaw
		}
	}
	if style&styleTerminate != 0 {
		return endCoded
	}
	return endNone
}
