// Macroblocks of RealVideo 3 and 4
// Copyright (c) 2007 Mike Melanson, Konstantin Shishkov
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

// Ported to Go from libavcodec/rv34.c in FFmpeg 9.1.

package rv34

import (
	"github.com/avsuite-go/ffmpeg/avcodec/picture"
	"github.com/avsuite-go/ffmpeg/avcodec/realvideo"
	"github.com/avsuite-go/ffmpeg/avutil"
)

// macroblockSize is the number of rows and columns of a macroblock.
const macroblockSize = 16

// kind is the type of a macroblock.
type kind uint8

// These are the types. The sequence is the same as in the stream of RealVideo 4.
const (
	kindIntra4   kind = iota // Each block of 4x4 pixels has its prediction mode.
	kindIntra16              // All pixels have the same prediction mode, and there is one more transform for the mean values.
	kindWhole                // The macroblock has one vector.
	kindQuarters             // Each block of 8x8 pixels has a vector.
	kindForward              // A macroblock of a B-picture with one vector to the previous reference.
	kindBackward             // The same for the subsequent reference.
	kindSkipped              // The macroblock has no data.
	kindDirect               // The vectors come from the subsequent reference.
	kindRows                 // There are two parts with 16x8 pixels.
	kindColumns              // There are two parts with 8x16 pixels.
	kindBoth                 // A macroblock of a B-picture with a vector for each reference.
	kindMixed                // As kindWhole, but with one more transform for the mean values.
	kindCount
)

// traits is a set of properties of a macroblock.
type traits uint8

// These are the properties. The value zero is for a macroblock that is not available.
const (
	isAvailable     traits = 1 << iota
	isIntra                // The macroblock has no motion.
	usesPrevious           // The vector for the previous reference is in the stream.
	usesNext               // The vector for the subsequent reference is in the stream.
	hasMeans               // There is one more transform for the mean values.
	isDivided              // The macroblock has more than one part.
	hasNoTexture           // The macroblock has no data.
	hasStrongFilter = isIntra | hasMeans
)

// kindTraits has the properties for each type.
var kindTraits = [kindCount]traits{
	kindIntra4:   isAvailable | isIntra,
	kindIntra16:  isAvailable | isIntra | hasMeans,
	kindWhole:    isAvailable | usesPrevious,
	kindQuarters: isAvailable | usesPrevious | isDivided,
	kindForward:  isAvailable | usesPrevious,
	kindBackward: isAvailable | usesNext,
	kindSkipped:  isAvailable | hasNoTexture,
	kindDirect:   isAvailable,
	kindRows:     isAvailable | usesPrevious | isDivided,
	kindColumns:  isAvailable | usesPrevious | isDivided,
	kindBoth:     isAvailable | usesPrevious | usesNext,
	kindMixed:    isAvailable | usesPrevious | hasMeans,
}

// The list of the neighbors has 4 columns and 3 rows. Its unit is a block of 8x8 pixels. The macroblock has the 4 blocks in the middle
// of the last two rows.
const (
	neighborColumns = 4
	aboveLeft       = 1
	above           = 2 // There are two blocks above.
	aboveRight      = 4
	left            = 5 // The second block to the left is one row below.
	inside          = 6
)

// macroblock has the properties of the current macroblock.
type macroblock struct {
	x, y      int // The position in units of macroblocks.
	kind      kind
	hasMeans  bool // There is one more transform for the mean values.
	neighbors [3 * neighborColumns]traits
	changes   [4]vector // The differences between the vectors and their predictions.

	codes       *codeSet // The variable-length codes for the coefficients.
	lumaTable   int      // The number of the first code for the luma blocks.
	chromaTable int      // The same for the chroma blocks.
	block       [16]int16
}

// index returns the number of the macroblock in the picture.
func (d *decoder) index() int { return d.y*d.mbWidth + d.x }

// target returns the pixels of a plane from the start of the macroblock, and the distance between two rows.
//
// Parameters:
//   - plane: the number of the plane.
func (d *decoder) target(plane int) ([]byte, int) {
	p, size := &d.current.planes[plane], macroblockSize>>min(plane, 1)
	return p.Pix[size*(d.y*p.Stride+d.x):], p.Stride
}

// findNeighbors finds the neighbors in the same slice.
func (d *decoder) findNeighbors() {
	d.neighbors = [len(d.neighbors)]traits{
		inside: isAvailable, inside + 1: isAvailable,
		inside + neighborColumns: isAvailable, inside + neighborColumns + 1: isAvailable,
	}
	at, distance := d.index(), d.x-d.startX+(d.y-d.startY)*d.mbWidth
	of := func(index int) traits { return kindTraits[d.current.kinds[index]] }
	if d.x > 0 && distance != 0 {
		t := of(at - 1)
		d.neighbors[left], d.neighbors[left+neighborColumns] = t, t
	}
	if distance >= d.mbWidth {
		t := of(at - d.mbWidth)
		d.neighbors[above], d.neighbors[above+1] = t, t
	}
	if d.x+1 < d.mbWidth && distance >= d.mbWidth-1 {
		d.neighbors[aboveRight] = of(at - d.mbWidth + 1)
	}
	if d.x > 0 && distance > d.mbWidth {
		d.neighbors[aboveLeft] = of(at - d.mbWidth - 1)
	}
}

// errKind shows that the type of a macroblock is not correct.
var errKind = picture.Invalid("type of a macroblock")

// decodeMacroblock decodes a macroblock.
func (d *decoder) decodeMacroblock() error {
	d.findNeighbors()
	at, isMoving := d.index(), d.picture != avutil.PictureI
	d.current.quantizers[at] = uint8(d.slice.quantizer)
	pattern, err := d.readMacroblock(isMoving)
	if err != nil {
		d.patterns[at], d.chromaPatterns[at] = 0xffff, 0xff
		d.edges[at] = 0xffff
		return err
	}
	d.patterns[at], d.chromaPatterns[at] = uint16(pattern), uint8(pattern>>16)
	d.edges[at] = 0xffff
	if isMoving {
		d.edges[at] = d.findEdges() | uint16(pattern)
	}
	switch {
	case kindTraits[d.kind]&isIntra == 0:
		d.addTexture(pattern)
	case d.hasMeans:
		d.drawWhole(pattern)
	default:
		return d.drawBlocks(pattern)
	}
	return nil
}

// readMacroblock reads the type, the modes and the vectors of a macroblock, and predicts the pixels if it has motion. It returns the
// pattern of the blocks with coefficients: 16 bits for the luma, and 4 bits for each chroma plane.
//
// Parameters:
//   - isMoving: the macroblock can have motion.
func (d *decoder) readMacroblock(isMoving bool) (int, error) {
	at := d.index()
	if isMoving {
		var err error
		if d.kind, err = d.readKind(d); err != nil {
			return 0, err
		}
		d.current.kinds[at], d.choices[at] = d.kind, d.kind
		if d.kind == kindSkipped {
			d.choices[at] = kindWhole
			if d.picture == avutil.PictureB {
				d.choices[at] = kindDirect
			}
		}
		if err := d.readMotion(); err != nil {
			return 0, err
		}
		if d.kind == kindSkipped {
			d.hasMeans = false
			d.setModes(0)
			return 0, nil
		}
	} else {
		d.kind = kindIntra4
		if d.r.Flag() {
			d.kind = kindIntra16
		} else if !d.isOld {
			d.r.Skip(1) // This bit is always 1.
		}
		d.current.kinds[at] = d.kind
	}
	d.hasMeans = kindTraits[d.kind]&hasMeans != 0

	d.lumaTable, d.chromaTable = 0, 1
	switch {
	case kindTraits[d.kind]&isIntra == 0:
		d.setModes(0)
		if d.kind == kindMixed {
			d.lumaTable = 2
		}
	case d.hasMeans:
		d.setModes(int8(d.r.Bits(2)))
		d.lumaTable, d.chromaTable = 2, 0
	default:
		if err := d.readModes(d, d.modeIndex()); err != nil {
			return 0, err
		}
		d.lumaTable, d.chromaTable = 1, 0
	}
	hasMotion := kindTraits[d.kind]&isIntra == 0 && d.kind != kindMixed
	d.codes = d.selectCodes(hasMotion)
	return d.readPattern(), nil
}

// modeIndex returns the position of the first prediction mode of the macroblock.
func (d *decoder) modeIndex() int { return 4*d.modeStride + 4*d.x + 4 }

// setModes stores the same prediction mode for all blocks of the macroblock.
//
// Parameters:
//   - mode: the mode.
func (d *decoder) setModes(mode int8) {
	at := d.modeIndex()
	for range 4 {
		row := d.modes[at:][:4]
		row[0], row[1], row[2], row[3] = mode, mode, mode, mode
		at += d.modeStride
	}
}

// addTexture adds the differences to the prediction of a macroblock with motion.
//
// Parameters:
//   - pattern: refer to [decoder.readMacroblock].
func (d *decoder) addTexture(pattern int) {
	if d.kind == kindMixed {
		d.addLuma(pattern, d.meansNext)
		d.codes = d.selectCodes(true)
	} else {
		dst, stride := d.target(0)
		scale := realvideo.Scales[d.slice.quantizer]
		for i := range 16 {
			if pattern>>i&1 != 0 {
				d.addBlock(dst[i>>2*4*stride+i&3*4:], stride, d.lumaTable, 0, scale, scale)
			}
		}
	}
	d.addChroma(pattern >> 16)
}

// addLuma adds the differences of the luma for a macroblock with one more transform for the mean values.
//
// Parameters:
//   - pattern: refer to [decoder.readMacroblock].
//   - quantizers: the quantizers of the mean values.
func (d *decoder) addLuma(pattern int, quantizers *[32]uint8) {
	means := [16]int16{}
	scale, meanScale := realvideo.Scales[d.slice.quantizer], realvideo.Scales[quantizers[d.slice.quantizer]]
	if d.readBlock(&means, 3, 0, meanScale, meanScale, scale) {
		inverseMeans(&means)
	} else {
		mean := int16(169 * 3 * int32(means[0]) >> 11)
		for i := range means {
			means[i] = mean
		}
	}
	dst, stride := d.target(0)
	for i, mean := range means {
		out := dst[i>>2*4*stride+i&3*4:]
		if pattern>>i&1 != 0 && d.readBlock(&d.block, d.lumaTable, 0, scale, scale, scale) {
			d.block[0] = mean
			addInverse(out, stride, &d.block)
		} else {
			addMean(out, stride, int32(mean))
		}
	}
}

// addChroma adds the differences of the two chroma planes.
//
// Parameters:
//   - pattern: the blocks with coefficients.
func (d *decoder) addChroma(pattern int) {
	meanScale, scale := realvideo.ChromaScales(d.slice.quantizer)
	for plane := 1; plane < 3; plane++ {
		dst, stride := d.target(plane)
		for i := range 4 {
			if pattern&1 != 0 {
				d.addBlock(dst[i>>1*4*stride+i&1*4:], stride, d.chromaTable, 1, meanScale, scale)
			}
			pattern >>= 1
		}
	}
}
