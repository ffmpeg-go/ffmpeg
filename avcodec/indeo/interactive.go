// Common parts of Indeo Video Interactive 4 and 5
// Copyright (c) 2009 Maxim Poliakovski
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

// Ported to Go from libavcodec/ivi.c and libavcodec/ivi.h in FFmpeg 9.1.

package indeo

import (
	"github.com/avsuite-go/ffmpeg/avcodec/picture"
	"github.com/avsuite-go/ffmpeg/avutil"
	"github.com/avsuite-go/ffmpeg/internal/bitio"
)

// layout has the sizes that need new buffers when they change.
type layout struct {
	width, height          int
	tileWidth, tileHeight  int
	lumaBands, chromaBands int
}

// isScalable tells if the luma has more than one band. A decoder can then use only the band with low frequencies.
func (l *layout) isScalable() bool { return l.lumaBands != 1 || l.chromaBands != 1 }

// checkBands examines the number of bands.
func (l *layout) checkBands() error {
	if l.isScalable() && (l.lumaBands != 4 || l.chromaBands != 1) {
		return picture.Invalid("number of bands")
	}
	return nil
}

// variant is the part that is different in the two codecs.
type variant interface {
	// readHeader reads the header of a picture.
	readHeader() error
	// readBandHeader reads the header of a band.
	readBandHeader(b *band) error
	// switchBuffers selects the buffers for the picture and its references.
	switchBuffers()
	// isNull tells if the packet has no picture.
	isNull() bool
	// join writes the luma of a picture with four bands.
	join(f *avutil.Frame, p *plane)
}

// interactive has the common parts of the decoders for Indeo Video Interactive 4 and 5. A plane has one band or four bands of a
// wavelet transform. A band has tiles, and a tile has macroblocks with one block or four blocks.
type interactive struct {
	picture.Base
	variant
	r           bitio.LittleReader
	layout      layout
	planes      [3]plane
	macroblocks codeTable // The codes for the differences of the quantizers and the motion vectors.
	corrected   runMap    // The run map of a band that changes it.
	joiner      joiner

	// The numbers of the buffers of a band. The second reference is only for a bidirectional picture of Indeo 4.
	current, reference, second int
	isDamaged                  [4]bool // The buffer has a picture with an error.
	kind, previousKind         int     // The type of this picture and of the previous one.
	isFour                     bool    // The codec is Indeo 4.
	isIntra                    bool    // The picture cannot have empty macroblocks.
	hasOnlyIntra               bool    // No macroblock has a reference.
	isBidirectional            bool
	hasQuantizers              bool // Also a macroblock without data in the first band has a difference for its quantizer.
}

// plane is a plane of the picture.
type plane struct {
	width, height int
	bands         []band
}

// band is a part of a plane.
type band struct {
	bandFormat
	plane, number         int
	width, height         int
	stride, alignedHeight int
	buffers               [4][]int16
	current               []int16 // The buffer that gets the picture.
	reference, second     []int16
	tiles                 []tile
	codes                 codeTable
	runs                  *runMap
	corrections           []uint8 // Pairs of symbols that change their meanings with each other in the run map.
	isEmpty               bool
	inheritsMovement      bool // The macroblocks use the motion vectors of the first band.
	inheritsQuantizer     bool // The macroblocks use the differences of the quantizers of the first band.
	hasQuantizers         bool // The macroblocks have differences of the quantizer.
	quantizer             int
}

// bandFormat has the parameters that are the same in the two planes with chroma of Indeo 5.
type bandFormat struct {
	macroblockSize, blockSize int
	half                      int // This is 1 if the unit of a motion vector is half a pixel.
	transform                 *transform
	isPredicted               bool // The first coefficient of a block without a reference has a prediction.
	scan                      []uint8
	quantizers                matrixSet // The factors are nil in Indeo 4.
}

// tile is a part of a band.
type tile struct {
	x, y, width, height int
	macroblockSize      int
	macroblocks         []macroblock
	reference           []macroblock // The macroblocks at the same position in the first band. This is nil for the first band.
}

// The types of a macroblock.
const (
	intraMacroblock = iota
	interMacroblock
	backwardMacroblock // The prediction is from the second reference.
	averageMacroblock  // The prediction is the average of the two references.
)

// vector is a motion vector.
type vector struct{ x, y int8 }

// macroblock has the information of a macroblock.
type macroblock struct {
	x, y             int
	kind             uint8
	pattern          uint8 // Bit i is one if block i has data.
	quantizer        int8  // The difference to the quantizer of the band.
	movement, second vector
}

// allocate makes new planes.
//
// Parameters:
//   - l: the sizes.
func (d *interactive) allocate(l layout) error {
	d.planes = [3]plane{}
	if err := avutil.CheckImageSize(l.width, l.height); err != nil {
		return err
	}
	if l.lumaBands < 1 || l.chromaBands < 1 {
		return picture.Invalid("number of bands")
	}
	for i := range d.planes {
		p := &d.planes[i]
		width, height, bands, alignment := l.width, l.height, l.lumaBands, 16
		if i > 0 {
			width, height, bands, alignment = (width+3)>>2, (height+3)>>2, l.chromaBands, 8
		}
		p.width, p.height, p.bands = width, height, make([]band, bands)
		if bands > 1 {
			width, height = (width+1)>>1, (height+1)>>1
		}
		for j := range p.bands {
			p.bands[j] = band{
				plane: i, number: j, width: width, height: height,
				stride: (width + alignment - 1) &^ (alignment - 1), alignedHeight: (height + alignment - 1) &^ (alignment - 1),
				codes: codeTable{defaults: &defaultCodes().blocks},
			}
		}
	}
	return nil
}

// divide makes the tiles of all bands.
func (d *interactive) divide() error {
	for i := range d.planes {
		width, height := d.layout.tileWidth, d.layout.tileHeight
		if i > 0 {
			width, height = (width+3)>>2, (height+3)>>2
		} else if len(d.planes[0].bands) == 4 {
			if width&1 != 0 || height&1 != 0 {
				return picture.Unsupported("odd size of a tile")
			}
			width, height = width>>1, height>>1
		}
		if width <= 0 || height <= 0 {
			return picture.Invalid("size of a tile")
		}
		for j := range d.planes[i].bands {
			b := &d.planes[i].bands[j]
			b.tiles = make([]tile, countBlocks(b.width, width)*countBlocks(b.height, height))
			if err := b.divide(width, height, d.planes[0].bands[0].tiles); err != nil {
				return err
			}
		}
	}
	return nil
}

// countBlocks returns the number of blocks in a length.
//
// Parameters:
//   - length: the length.
//   - size: the size of a block.
func countBlocks(length, size int) int { return (length + size - 1) / size }

// divide sets the positions of the tiles.
//
// Parameters:
//   - width, height: the size of a tile.
//   - first: the tiles of the first band.
func (b *band) divide(width, height int, first []tile) error {
	for i := range b.tiles {
		across := countBlocks(b.width, width)
		t := &b.tiles[i]
		*t = tile{x: i % across * width, y: i / across * height, macroblockSize: b.macroblockSize}
		t.width, t.height = min(b.width-t.x, width), min(b.height-t.y, height)
		t.macroblocks = make([]macroblock, t.count(b.macroblockSize))
		if b.plane == 0 && b.number == 0 {
			continue
		}
		if i >= len(first) || len(first[i].macroblocks) != len(t.macroblocks) {
			return picture.Invalid("number of macroblocks")
		}
		t.reference = first[i].macroblocks
	}
	return nil
}

// count returns the number of macroblocks in a tile.
//
// Parameters:
//   - size: the size of a macroblock.
func (t *tile) count(size int) int { return countBlocks(t.width, size) * countBlocks(t.height, size) }

// buffer returns a buffer of a band.
//
// Parameters:
//   - number: the number of the buffer.
func (b *band) buffer(number int) []int16 {
	if b.buffers[number] == nil {
		b.buffers[number] = make([]int16, b.stride*b.alignedHeight)
	}
	return b.buffers[number]
}

// extraBuffer is the number of the buffer that only a stream with four bands can use.
const extraBuffer = 2

// readPicture decodes a picture after its header. It returns no frame if the packet has no picture.
func (d *interactive) readPicture() (*avutil.Frame, error) {
	if len(d.planes[0].bands) == 0 {
		return nil, picture.Invalid("sequence of the pictures")
	}
	d.switchBuffers()
	if d.isNull() {
		return nil, d.checkNull()
	}
	d.isDamaged[d.current] = true
	for i := range d.planes {
		for j := range d.planes[i].bands {
			if err := d.readBand(&d.planes[i].bands[j]); err != nil {
				return nil, err
			}
		}
	}
	d.isDamaged[d.current] = false
	width, height := d.planes[0].width, d.planes[0].height
	if err := d.SetSize(width, height); err != nil {
		return nil, err
	}
	f, err := d.NewBlockFrame(width, height)
	if err != nil {
		return nil, err
	}
	if d.layout.isScalable() {
		d.join(f, &d.planes[0])
	} else {
		copyBand(f, 0, &d.planes[0])
	}
	copyBand(f, 1, &d.planes[2])
	copyBand(f, 2, &d.planes[1])
	return f, nil
}

// checkNull examines if there can be a packet without a picture at this position of the stream.
func (d *interactive) checkNull() error {
	if d.layout.isScalable() || d.isDamaged[d.current] {
		return picture.Invalid("sequence of the pictures")
	}
	for i := range d.planes {
		if d.planes[i].bands[0].current == nil {
			return picture.Invalid("sequence of the pictures")
		}
	}
	return nil
}

// readBand reads a band.
//
// Parameters:
//   - b: the band.
func (d *interactive) readBand(b *band) error {
	if !d.layout.isScalable() && (d.current == extraBuffer || d.reference == extraBuffer) {
		return picture.Invalid("sequence of the pictures")
	}
	b.current, b.reference, b.second = b.buffer(d.current), b.buffer(d.reference), nil
	if d.isBidirectional {
		b.reference, b.second = b.buffer(d.second), b.reference
	}
	if err := d.readBandHeader(b); err != nil {
		return err
	}
	if b.isEmpty {
		return picture.Invalid("empty band")
	}
	if len(b.corrections) > 0 {
		d.corrected = *b.runs
		b.runs = &d.corrected
		for i := 0; i < len(b.corrections); i += 2 {
			d.corrected.swap(b.corrections[i], b.corrections[i+1])
		}
	}
	position := d.r.Position()
	for i := range b.tiles {
		t := &b.tiles[i]
		if t.macroblockSize != b.macroblockSize || d.planes[0].bands[0].macroblockSize < b.macroblockSize {
			return picture.Invalid("size of the macroblocks")
		}
		if d.r.Flag() {
			if err := b.copyTile(t, d.vectorShift(b)); err != nil {
				return err
			}
			continue
		}
		size := d.readTileSize()
		if size == 0 {
			return picture.Invalid("size of a tile")
		}
		if err := d.readMacroblocks(b, t); err != nil {
			return err
		}
		if err := d.readBlocks(b, t); err != nil {
			return err
		}
		if (d.r.Position()-position)>>3 != size {
			return picture.Invalid("size of a tile")
		}
		position += size << 3
	}
	d.r.Align()
	return nil
}

// readTileSize reads the number of bytes of a tile.
func (d *interactive) readTileSize() (size int) {
	const longSize = 255
	if d.r.Flag() {
		if size = int(d.r.Bits(8)); size == longSize {
			size = int(d.r.Bits(24))
		}
	}
	d.r.Align()
	return size
}

// readCorrections reads the pairs of symbols that change their meanings with each other.
func (d *interactive) readCorrections() ([]uint8, error) {
	const mostCorrections = 61
	n := d.r.Bits(8)
	if n > mostCorrections {
		return nil, picture.Invalid("number of corrections")
	}
	corrections := make([]uint8, 2*n)
	for i := range corrections {
		corrections[i] = uint8(d.r.Bits(8))
	}
	return corrections, nil
}

// readRunMap reads the number of a run map.
//
// Parameters:
//   - isPresent: false if the stream has no number.
func (d *interactive) readRunMap(isPresent bool) *runMap {
	number := 8
	if isPresent {
		number = int(d.r.Bits(3))
	}
	return &defaultRuns()[number]
}

// vectorShift returns the difference between the scale of the motion vectors in the first band and in another one.
//
// Parameters:
//   - b: the other band.
func (d *interactive) vectorShift(b *band) int {
	return d.planes[0].bands[0].macroblockSize>>3 - b.macroblockSize>>3
}

// scale changes the scale of a motion vector.
//
// Parameters:
//   - shift: the difference between the scales, from [interactive.vectorShift].
func (v vector) scale(shift int) vector {
	if shift == 0 {
		return v
	}
	one := func(length int8) int8 {
		n := int(length)
		if n > 0 {
			n++
		}
		return int8((n + shift - 1) >> uint(shift))
	}
	return vector{one(v.x), one(v.y)}
}

// contains tells if a macroblock at a position plus a motion vector is in a band.
//
// Parameters:
//   - x, y: the position of the macroblock.
//   - v: the motion vector.
func (b *band) contains(x, y int, v vector) bool {
	x, y = x+int(v.x)>>b.half, y+int(v.y)>>b.half
	return x >= 0 && y >= 0 && x+b.macroblockSize+int(v.x)&b.half <= b.stride &&
		y+b.macroblockSize+int(v.y)&b.half <= b.alignedHeight
}

// errVector shows that a motion vector is not correct.
var errVector = picture.Invalid("motion vector")

// copyTile writes a tile that has no data.
//
// Parameters:
//   - b: the band.
//   - t: the tile.
//   - shift: the value of [interactive.vectorShift].
func (b *band) copyTile(t *tile, shift int) error {
	if len(t.macroblocks) != t.count(b.macroblockSize) {
		return picture.Invalid("number of macroblocks")
	}
	isFirst := !b.hasQuantizers && b.plane == 0 && b.number == 0
	isMoved := false
	for i := range t.macroblocks {
		m := &t.macroblocks[i]
		t.place(m, i, b.macroblockSize)
		m.kind, m.pattern = interMacroblock, 0
		if isFirst {
			m.quantizer, m.movement = int8(b.quantizer), vector{}
		}
		if t.reference == nil {
			continue
		}
		if b.inheritsQuantizer {
			m.quantizer = t.reference[i].quantizer
		}
		if b.inheritsMovement {
			m.movement = t.reference[i].movement.scale(shift)
			isMoved = isMoved || m.movement != vector{}
			if !b.contains(m.x, m.y, m.movement) {
				return errVector
			}
		}
	}
	if !b.inheritsMovement || !isMoved {
		for y := range t.height {
			at := (t.y+y)*b.stride + t.x
			copy(b.current[at:at+t.width], b.reference[at:])
		}
		return nil
	}
	for i := range t.macroblocks {
		m := &t.macroblocks[i]
		v := movement{first: b.split(m.movement), second: splitVector{kind: noMovement}}
		for y := m.y; y < m.y+b.macroblockSize; y += b.blockSize {
			for x := m.x; x < m.x+b.macroblockSize; x += b.blockSize {
				if err := b.move(x, y, &v, false); err != nil {
					return err
				}
			}
		}
	}
	return nil
}

// place sets the position of a macroblock.
//
// Parameters:
//   - m: the macroblock.
//   - i: the number of the macroblock.
//   - size: the size of a macroblock.
func (t *tile) place(m *macroblock, i, size int) {
	across := countBlocks(t.width, size)
	m.x, m.y = t.x+i%across*size, t.y+i/across*size
}

// readDelta reads a difference with a sign.
func (d *interactive) readDelta() int32 { return signed(d.r.VLC(d.macroblocks.VLC)) }

// readMacroblocks reads the information of the macroblocks of a tile.
//
// Parameters:
//   - b: the band.
//   - t: the tile.
func (d *interactive) readMacroblocks(b *band, t *tile) error {
	hasQuantizers := d.isFour || b.hasQuantizers
	if !d.isFour && t.reference == nil && (b.hasQuantizers && b.inheritsQuantizer || b.inheritsMovement) {
		return picture.Invalid("reference of a tile")
	}
	if len(t.macroblocks) != t.count(b.macroblockSize) {
		return picture.Invalid("number of macroblocks")
	}
	shift := d.vectorShift(b)
	blocks, typeBits := 1, 1
	if b.macroblockSize != b.blockSize {
		blocks = 4
	}
	if d.isBidirectional {
		typeBits = 2
	}
	// The first band can have differences for all macroblocks, because the other bands can use them.
	hasAll := b.plane == 0 && b.number == 0 && d.hasQuantizers
	var x, y int32 // The last motion vector.
	for i := range t.macroblocks {
		m := &t.macroblocks[i]
		*m = macroblock{}
		t.place(m, i, b.macroblockSize)
		var inherited vector
		if b.inheritsMovement && t.reference != nil {
			inherited = t.reference[i].movement.scale(shift)
		}
		if d.isFour && d.r.Left() < 1 {
			return picture.Invalid("size of a tile")
		}
		if d.r.Flag() {
			if d.isIntra {
				return picture.Invalid("empty macroblock")
			}
			m.kind = interMacroblock
			if hasAll {
				m.quantizer = d.readQuantizer()
			}
			m.movement = inherited
		} else {
			switch {
			case b.inheritsMovement:
				if t.reference == nil {
					return picture.Invalid("reference of a tile")
				}
				m.kind = t.reference[i].kind
			case !d.hasOnlyIntra:
				m.kind = uint8(d.r.Bits(typeBits))
			}
			m.pattern = uint8(d.r.Bits(blocks))
			switch {
			case !hasQuantizers:
			case b.inheritsQuantizer:
				if t.reference != nil {
					m.quantizer = t.reference[i].quantizer
				}
			case m.pattern != 0 || hasAll:
				m.quantizer = d.readQuantizer()
			}
			switch {
			case m.kind == intraMacroblock:
			case b.inheritsMovement:
				m.movement = inherited
			default:
				y += d.readDelta()
				x += d.readDelta()
				m.movement = vector{int8(x), int8(y)}
				if m.kind == averageMacroblock {
					y += d.readDelta()
					x += d.readDelta()
					m.second = vector{int8(-x), int8(-y)}
				}
			}
			if m.kind == backwardMacroblock {
				m.second, m.movement = vector{-m.movement.x, -m.movement.y}, vector{}
			}
		}
		if m.kind != intraMacroblock && !b.hasReference(m) {
			return errVector
		}
	}
	d.r.Align()
	return nil
}

// readQuantizer reads the difference to the quantizer of the band.
func (d *interactive) readQuantizer() int8 {
	return int8(signed(int32(int8(d.r.VLC(d.macroblocks.VLC)))))
}

// hasReference tells if the first and the last pixel of the prediction of a macroblock are in the buffer of a band.
//
// Parameters:
//   - m: the macroblock.
func (b *band) hasReference(m *macroblock) bool {
	x, y, last := int(m.movement.x), int(m.movement.y), b.macroblockSize-1
	first := m.x + x>>b.half + (m.y+y>>b.half)*b.stride
	end := m.x + (x+b.half)>>b.half + last + (m.y+last+(y+b.half)>>b.half)*b.stride
	return first >= 0 && end < b.stride*b.alignedHeight
}
