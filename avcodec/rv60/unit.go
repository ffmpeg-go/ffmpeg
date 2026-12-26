// Units of RealVideo 6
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

// Ported to Go from libavcodec/rv60dec.c in FFmpeg 9.1.

package rv60

import (
	"math/bits"
	"slices"

	"github.com/avsuite-go/ffmpeg/avcodec/blocks"
	"github.com/avsuite-go/ffmpeg/avcodec/picture"
	"github.com/avsuite-go/ffmpeg/avcodec/realvideo"
	"github.com/avsuite-go/ffmpeg/avutil"
	"github.com/avsuite-go/ffmpeg/internal/bitio"
)

// These are the sizes of the parts of a picture in pixels.
const (
	unitSize  = 64 // The largest unit. A row of these units is a slice.
	smallest  = 8  // The smallest unit.
	blockSize = 4  // The smallest block with its own motion or prediction mode.
)

// unitKind is the type of a unit.
type unitKind uint8

const (
	unitIntra   unitKind = iota // The unit has no motion.
	unitMoved                   // The unit has vectors and coefficients.
	unitSkipped                 // The unit has the motion of an adjacent unit, and no coefficients.
	unitSame                    // The unit has the motion of an adjacent unit, and coefficients.
)

// partition tells how a unit with motion has parts with different vectors.
type partition uint8

const (
	wholeUnit partition = iota
	twoRows
	twoColumns
	fourSquares
	lowTop
	lowBottom
	narrowLeft
	narrowRight
)

// areas returns the parts of a unit. The second result is their number.
//
// Parameters:
//   - size: the size of the unit.
func (p partition) areas(size int) ([4]area, int) {
	half, quarter := size/2, size/4
	// split makes two parts.
	split := func(first int, isVertical bool) ([4]area, int) {
		if isVertical {
			return [4]area{{0, 0, first, size}, {first, 0, size - first, size}}, 2
		}
		return [4]area{{0, 0, size, first}, {0, first, size, size - first}}, 2
	}
	switch p {
	case twoRows:
		return split(half, false)
	case twoColumns:
		return split(half, true)
	case fourSquares:
		return [4]area{{0, 0, half, half}, {half, 0, half, half}, {0, half, half, half}, {half, half, half, half}}, 4
	case lowTop:
		return split(quarter, false)
	case lowBottom:
		return split(size-quarter, false)
	case narrowLeft:
		return split(quarter, true)
	case narrowRight:
		return split(size-quarter, true)
	}
	return [4]area{{0, 0, size, size}}, 1
}

// block is the information of 4x4 pixels.
type block struct {
	motion motion
	mode   uint8 // The prediction mode of a unit without motion.
}

// unitInformation is the information that other units and the loop filter need. There is one for each 8x8 pixels.
type unitInformation struct {
	kind    unitKind
	isWhole bool // The unit has only one part.
}

// unit is the unit that the decoder reads.
type unit struct {
	unitInformation
	x, y, size int
	block      int // The index of the first block.
}

// row decodes one row of the largest units.
type row struct {
	d         *decoder
	r         bitio.Reader
	quantizer int                   // The quantizer of the present unit.
	set       int                   // The quantizer for the selection of the codes.
	codes     [2]*realvideo.Codes   // The codes of the coefficients without motion and with motion.
	scales    [3]int32              // The factors for the luma, the first coefficient of the chroma, and the other coefficients of the chroma.
	coded     uint64                // The 8x8 pixels with coefficients.
	splits    []bool                // Tells for each unit if it has four parts.
	allSplits [1 + 4 + 16 + 64]bool // The memory for splits.
	predictor predictor
	second    [3]blocks.Plane     // The prediction from the second reference.
	spare     []byte              // Memory for blocks that are partially outside of the reference.
	middle    [16 * (64 + 5)]byte // The result of the first of two filters.
	luma      [256]int16
	chroma    [2][64]int16
}

// codedBit returns the bit for 8x8 pixels in row.coded.
//
// Parameters:
//   - x, y: the position of the pixels.
func codedBit(x, y int) uint64 { return 1 << (y%unitSize/smallest*8 + x%unitSize/smallest) }

// unitAt returns the information of the unit at a position.
//
// Parameters:
//   - x, y: the position.
func (d *decoder) unitAt(x, y int) *unitInformation {
	return &d.units[y/smallest*d.blockStride/2+x/smallest]
}

// decodeUnit decodes a unit, or its four parts.
//
// Parameters:
//   - x, y, size: the position and the size.
func (r *row) decodeUnit(x, y, size int) error {
	d := r.d
	if x >= d.width || y >= d.height {
		return nil
	}
	isSplit := x+size > d.width || y+size > d.height || size > smallest && r.r.Flag()
	r.splits = append(r.splits, isSplit)
	if isSplit {
		half := size / 2
		for i := range 4 {
			if err := r.decodeUnit(x+i&1*half, y+i>>1*half, half); err != nil {
				return err
			}
		}
		return nil
	}
	u := unit{x: x, y: y, size: size, block: y/blockSize*d.blockStride + x/blockSize}
	if d.picture != avutil.PictureI {
		u.kind = unitKind(r.r.Bits(2))
	}
	var err error
	if u.kind == unitIntra {
		err = r.readIntra(&u)
	} else {
		err = r.readMoved(&u)
	}
	if err != nil {
		return err
	}
	if r.quantizer >= len(realvideo.Scales) {
		return picture.Invalid("quantizer")
	}
	isIntra := u.kind == unitIntra
	switch {
	case u.kind == unitSkipped:
	case size == 8 && u.isWhole:
		r.addSmall(&u)
	case size == 8:
		r.addSmallest(&u)
	case size == 16 && !isIntra && !u.isWhole:
		r.addParts(&u)
	default:
		r.addLarge(&u)
	}
	return nil
}

// store sets the information of a unit.
//
// Parameters:
//   - u: the unit.
func (d *decoder) store(u *unit) {
	for y := 0; y < u.size; y += smallest {
		for x := 0; x < u.size; x += smallest {
			*d.unitAt(u.x+x, u.y+y) = u.unitInformation
		}
	}
}

// storeBlocks calls a function for each block of an area.
//
// Parameters:
//   - a: the area.
//   - set: changes the block.
func (d *decoder) storeBlocks(a area, set func(b *block)) {
	for y := range a.height / blockSize {
		line := d.blocks[(a.y/blockSize+y)*d.blockStride+a.x/blockSize:][:a.width/blockSize]
		for i := range line {
			set(&line[i])
		}
	}
}

// readMoved reads the motion of a unit and predicts the unit.
//
// Parameters:
//   - u: the unit.
func (r *row) readMoved(u *unit) error {
	d := r.d
	parts, count := wholeUnit.areas(u.size)
	u.isWhole = true
	if u.kind == unitMoved {
		width := 3
		if u.size == smallest {
			width = 2
		}
		p := partition(r.r.Bits(width))
		u.isWhole = p == wholeUnit
		parts, count = p.areas(u.size)
		var read [4]motion
		for i := range count {
			read[i] = r.readMotion(u.size, u.isWhole)
		}
		for i := range count {
			a := &parts[i]
			a.x, a.y = a.x+u.x, a.y+u.y
			m := read[i]
			for direction := range m.vectors {
				if m.source.has(direction) {
					m.vectors[direction] = m.vectors[direction].add(
						d.predictVector(a.x/blockSize, a.y/blockSize, a.width/blockSize, m.source, direction))
				}
			}
			d.storeBlocks(*a, func(b *block) { b.motion = m })
		}
	} else {
		number := 0
		for number < 3 && r.r.Flag() {
			number++
		}
		m := d.skipMotion(u, number)
		parts[0].x, parts[0].y = u.x, u.y
		d.storeBlocks(parts[0], func(b *block) { b.motion = m })
	}
	d.store(u)
	for _, a := range parts[:count] {
		m := &d.blocks[a.y/blockSize*d.blockStride+a.x/blockSize].motion
		needsNext := m.source != fromLast
		if m.source.isLast() && d.last.Frame == nil || needsNext && d.next.Frame == nil {
			return errNoReference
		}
		r.predictPart(a, m)
	}
	return nil
}

// modeCode is the code of a prediction mode in the data.
type modeCode struct {
	isCandidate bool // The value is a number in the list of the probable modes.
	value       int
}

// candidateModes are the most frequent prediction modes.
var candidateModes = [6]uint8{modePlane, modeMean, modeHorizontal, modeVertical, 18, 2}

// readMode reads a prediction mode.
func (r *row) readMode() modeCode {
	if r.r.Flag() {
		return modeCode{true, readTernary(&r.r)}
	}
	return modeCode{false, int(r.r.Bits(5))}
}

// readIntra reads the prediction modes of a unit without motion and predicts the unit. If the unit has four modes, the function
// predicts only the chroma.
//
// Parameters:
//   - u: the unit.
func (r *row) readIntra(u *unit) error {
	d := r.d
	u.isWhole = u.size != smallest || !r.r.Flag()
	switch {
	case !u.isWhole:
		var codes [4]modeCode
		for i := range codes {
			codes[i] = r.readMode()
		}
		for i, code := range codes {
			d.blocks[u.block+i>>1*d.blockStride+i&1].mode = d.findMode(u, code, blockSize, i)
		}
	case u.size == unitSize:
		mode := uint8(modeMean)
		if r.r.Flag() {
			mode = modePlane
		}
		d.storeBlocks(area{u.x, u.y, u.size, u.size}, func(b *block) { b.mode = mode })
	default:
		mode := d.findMode(u, r.readMode(), u.size, 0)
		d.storeBlocks(area{u.x, u.y, u.size, u.size}, func(b *block) { b.mode = mode })
	}
	d.store(u)
	mode := int(d.blocks[u.block].mode)
	if u.isWhole {
		r.predictIntra(0, u.x, u.y, u.size, mode)
	}
	r.predictIntra(1, u.x, u.y, u.size, mode)
	r.predictIntra(2, u.x, u.y, u.size, mode)
	return nil
}

// findMode returns a prediction mode. The modes of the adjacent blocks are more probable than the other ones.
//
// Parameters:
//   - u: the unit.
//   - code: the data of the mode.
//   - size: the size of the area with this mode.
//   - i: the number of the block in a unit with four modes, or zero.
func (d *decoder) findMode(u *unit, code modeCode, size, i int) uint8 {
	right, below := i&1, i>>1
	at := u.block + below*d.blockStride + right
	var list [3]uint8
	count := 0
	add := func(mode uint8) {
		if count < len(list) && !slices.Contains(list[:count], mode) {
			list[count] = mode
			count++
		}
	}
	isIntra := func(x, y int) bool { return d.unitAt(u.x+x, u.y+y).kind == unitIntra }
	if u.y > 0 && u.x+right*blockSize+size <= d.width && isIntra(0, -1) {
		add(d.blocks[u.block-d.blockStride+right].mode)
	}
	if u.x > 0 && u.y+below*blockSize+size <= d.height && isIntra(-1, 0) {
		add(d.blocks[u.block+below*d.blockStride-1].mode)
	}
	// The third neighbor is diagonal, but not for the last block.
	x, y, corner := -1, -1, at-d.blockStride-1
	switch i {
	case 1:
		x = 0
	case 2:
		y = 0
	case 3:
		y, corner = 0, at-d.blockStride-2
	}
	if (u.x > 0 || x == 0) && (u.y > 0 || y == 0) && isIntra(x, y) {
		add(d.blocks[corner].mode)
	}
	for _, mode := range candidateModes {
		add(mode)
	}
	if code.isCandidate {
		return list[code.value]
	}
	slices.Sort(list[:])
	mode := uint8(code.value)
	for _, probable := range list {
		if mode >= probable {
			mode++
		}
	}
	return mode
}

// predictIntra predicts a square from the adjacent pixels.
//
// Parameters:
//   - plane: the number of the plane.
//   - x, y, size: the position and the size in the luma.
//   - mode: the prediction mode.
func (r *row) predictIntra(plane, x, y, size, mode int) {
	d := r.d
	p, shift := &d.current.planes[plane], min(plane, 1)
	// The part of a large unit to the right or below is available if it comes before the present part.
	column, line := x%unitSize/size, y%unitSize/size
	hasRight := y > 0 && x+2*size <= d.width && ones(column)&line == 0
	last := unitSize/size - 1
	hasBelow := x > 0 && y+2*size <= d.height && ones(last-column)&(last-line) != 0
	at := y>>shift*p.Stride + x>>shift
	corner := at - p.Stride - 1
	r.predictor.top.load(p.Pix, corner, 1, size>>shift, y > 0, x > 0, hasRight)
	r.predictor.left.load(p.Pix, corner, p.Stride, size>>shift, x > 0, y > 0, hasBelow)
	r.predictor.predict(p.Pix[at:], p.Stride, size>>shift, mode, plane == 0)
}

// ones returns the bits below the lowest bit that is zero.
//
// Parameters:
//   - v: the number.
func ones(v int) int { return 1<<bits.TrailingZeros(^uint(v)) - 1 }

// codesFor returns the codes of the coefficients.
//
// Parameters:
//   - u: the unit.
func (r *row) codesFor(u *unit) *realvideo.Codes {
	if u.kind == unitIntra {
		return r.codes[0]
	}
	return r.codes[1]
}

// patternKind returns the kind of the codes for the coded blocks.
//
// Parameters:
//   - u: the unit.
//   - isSmall: the transforms have 4x4 coefficients.
func (u *unit) patternKind(isSmall bool) int {
	kind := patternIntra
	if u.kind != unitIntra {
		kind = patternInter
	}
	if isSmall {
		kind--
	}
	return kind
}

// readPattern reads the coded blocks of 16x16 pixels. The first 16 bits are for the luma. There are 4 bits for each chroma plane after
// them.
//
// Parameters:
//   - kind: refer to [unit.patternKind].
func (r *row) readPattern(kind int) (pattern int) {
	for i, codes := range tables().large[interSet(r.set)][kind] {
		part := int(r.r.VLC(codes))
		pattern |= (part&3|part&12<<2)<<(i&1*2+i&2*4) | part>>4&1<<(16+i) | part>>5&1<<(20+i)
	}
	return pattern
}

// readLuma reads 4x4 coefficients of the luma.
//
// Parameters:
//   - codes: the codes.
//   - at: the position of the coefficients in row.luma.
//   - stride: the distance between two rows of coefficients.
func (r *row) readLuma(codes *realvideo.Codes, at, stride int) {
	codes.ReadBlock(&r.r, r.luma[at:], stride, 0, 0, r.scales[0], r.scales[0], r.scales[0])
}

// readChroma reads 4x4 coefficients of the chroma.
//
// Parameters:
//   - codes: the codes.
//   - plane: 0 or 1.
//   - at, stride: refer to [row.readLuma].
//   - isMean: the first coefficient is the mean value of a transform.
func (r *row) readChroma(codes *realvideo.Codes, plane, at, stride int, isMean bool) {
	scale := r.scales[2]
	if isMean {
		scale = r.scales[1]
	}
	codes.ReadBlock(&r.r, r.chroma[plane][at:], stride, 1, 1, scale, r.scales[2], r.scales[2])
}

// pixelsAt returns the pixels of a plane from a position.
//
// Parameters:
//   - plane: the number of the plane.
//   - x, y: the position in this plane.
func (r *row) pixelsAt(plane, x, y int) ([]byte, int) {
	p := &r.d.current.planes[plane]
	return p.Pix[y*p.Stride+x:], p.Stride
}

// readSmallChroma reads the coefficients of the chroma for 8x8 pixels of the luma.
//
// Parameters:
//   - u: the unit.
//   - pattern: a bit for each of the two planes.
func (r *row) readSmallChroma(u *unit, pattern int) {
	for i := range r.chroma {
		if pattern>>i&1 != 0 {
			r.readChroma(r.codesFor(u), i, 0, 4, true)
		}
	}
}

// addSmallChroma adds the coefficients of [row.readSmallChroma].
//
// Parameters: refer to readSmallChroma.
func (r *row) addSmallChroma(u *unit, pattern int) {
	for i := range r.chroma {
		if pattern>>i&1 != 0 {
			dst, stride := r.pixelsAt(1+i, u.x/2, u.y/2)
			addInverse(dst, stride, r.chroma[i][:], 4)
		}
	}
}

// addSmall reads and adds the coefficients of a unit with 8x8 pixels and one transform.
//
// Parameters:
//   - u: the unit.
func (r *row) addSmall(u *unit) {
	pattern := int(r.r.VLC(tables().small[interSet(r.set)][u.patternKind(false)]))
	if pattern == 0 {
		return
	}
	r.coded |= codedBit(u.x, u.y)
	for i := range 4 {
		if pattern>>i&1 != 0 {
			r.readLuma(r.codesFor(u), i&1*4+i&2*16, 8)
		}
	}
	r.readSmallChroma(u, pattern>>4)
	if pattern&15 != 0 {
		dst, stride := r.pixelsAt(0, u.x, u.y)
		addInverse(dst, stride, r.luma[:], 8)
	}
	r.addSmallChroma(u, pattern>>4)
}

// addSmallest reads and adds the coefficients of a unit with 8x8 pixels and four transforms. If the unit has no motion, the function
// predicts each block immediately before it adds the coefficients.
//
// Parameters:
//   - u: the unit.
func (r *row) addSmallest(u *unit) {
	pattern := int(r.r.VLC(tables().small[interSet(r.set)][u.patternKind(true)]))
	if pattern != 0 {
		r.coded |= codedBit(u.x, u.y)
	}
	for i := range 4 {
		if pattern>>i&1 != 0 {
			r.readLuma(r.codesFor(u), 16*i, 4)
		}
	}
	r.readSmallChroma(u, pattern>>4)
	for i := range 4 {
		x, y := u.x+i&1*4, u.y+i&2*2
		if u.kind == unitIntra {
			r.predictIntra(0, x, y, blockSize, int(r.d.blocks[u.block+i>>1*r.d.blockStride+i&1].mode))
		}
		if pattern>>i&1 != 0 {
			dst, stride := r.pixelsAt(0, x, y)
			addInverse(dst, stride, r.luma[16*i:], 4)
		}
	}
	r.addSmallChroma(u, pattern>>4)
}

// addParts reads and adds the coefficients of a unit with 16x16 pixels and more than one vector. All transforms have 4x4 coefficients.
//
// Parameters:
//   - u: the unit.
func (r *row) addParts(u *unit) {
	if !r.r.Flag() {
		return
	}
	pattern, codes := r.readPattern(u.patternKind(true)), r.codesFor(u)
	for i := range 16 {
		if pattern>>i&1 != 0 {
			x, y := u.x+i&3*4, u.y+i>>2*4
			r.readLuma(codes, 0, 4)
			dst, stride := r.pixelsAt(0, x, y)
			addInverse(dst, stride, r.luma[:], 4)
			r.coded |= codedBit(x, y)
		}
	}
	for i := range 8 {
		if pattern>>(16+i)&1 != 0 {
			x, y := i&1*4, i>>1&1*4
			r.readChroma(codes, i>>2, 0, 4, true)
			dst, stride := r.pixelsAt(1+i>>2, u.x/2+x, u.y/2+y)
			addInverse(dst, stride, r.chroma[i>>2][:], 4)
			r.coded |= codedBit(u.x+2*x, u.y+2*y)
		}
	}
}

// addLarge reads and adds the coefficients of a unit with transforms of 16x16 coefficients for the luma, and 8x8 for the chroma.
//
// Parameters:
//   - u: the unit.
func (r *row) addLarge(u *unit) {
	count, codes := u.size/16, r.codesFor(u)
	present := r.r.Bits(count * count)
	for i := range count * count {
		if present>>i&1 == 0 {
			continue
		}
		x, y := u.x+i%count*16, u.y+i/count*16
		r.coded |= codedBit(x, y) * 0x303 // These are four squares.
		pattern := r.readPattern(u.patternKind(false))
		for j := range 16 {
			if pattern>>j&1 != 0 {
				r.readLuma(codes, j&3*4+j>>2*64, 16)
			}
		}
		for j := range 8 {
			if pattern>>(16+j)&1 != 0 {
				r.readChroma(codes, j>>2, j&1*4+j>>1&1*32, 8, j&3 == 0)
			}
		}
		if pattern&0xffff != 0 {
			dst, stride := r.pixelsAt(0, x, y)
			addInverse(dst, stride, r.luma[:], 16)
		}
		for j := range r.chroma {
			if pattern>>(16+4*j)&15 != 0 {
				dst, stride := r.pixelsAt(1+j, x/2, y/2)
				addInverse(dst, stride, r.chroma[j][:], 8)
			}
		}
	}
}
