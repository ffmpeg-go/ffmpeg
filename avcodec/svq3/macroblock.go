// Macroblocks of Sorenson Video 3
// Copyright (c) 2003 The FFmpeg Project
// Copyright (c) 2003 Michael Niedermayer <michaelni@gmx.at>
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

// Ported to Go from libavcodec/svq3.c and libavcodec/h264_parse.c and libavcodec/h264pred.c in FFmpeg 9.1.

package svq3

import (
	"github.com/avsuite-go/ffmpeg/avcodec/blocks"
	"github.com/avsuite-go/ffmpeg/avcodec/intra"
	"github.com/avsuite-go/ffmpeg/avcodec/picture"
	"github.com/avsuite-go/ffmpeg/avutil"
)

// macroblockSize is the number of rows and columns of a macroblock.
const macroblockSize = 16

// These are the numbers of the types of a macroblock.
const (
	kindSkipped = 0
	kindIntra4  = 8  // Each block of 4x4 pixels has its prediction mode. The types from 1 to 7 have motion.
	kindIntra16 = 9  // This is the first of 24 types with a prediction for the complete macroblock.
	kindGray    = 33 // The prediction does not use the pixels around the macroblock.
)

// unknownMode is the prediction mode of a block that is not available. Its slice is not the current one.
const unknownMode = -1

// These are the indexes in the list of the modes at the edges of a macroblock. The first 4 modes are for the lowest row. The
// others are for the last column, from the bottom to the top.
const (
	modeRightBottom = 3
	modeRightTop    = 6
)

// macroblock has the properties of the current macroblock.
type macroblock struct {
	x, y         int        // The position in units of macroblocks.
	coded        uint64     // The blocks with coefficients. The number of a block is the number of the bit.
	blockModes   [5][5]int8 // The modes of the 4x4 blocks. The first row and the first column are from the neighbors.
	wholeMode    int        // The mode for 16x16 pixels.
	means        [16]int16  // The transform of the mean values of the luma.
	coefficients [48 * blockSize]int16
}

// forgetNeighbors makes the macroblocks of the previous slice unavailable.
func (d *decoder) forgetNeighbors() {
	unknown := [8]int8{unknownMode, unknownMode, unknownMode, unknownMode, unknownMode, unknownMode, unknownMode, unknownMode}
	row := d.modes[d.y*d.mbWidth:]
	for x := range d.x {
		row[x] = unknown
	}
	if d.y == 0 {
		return
	}
	above := d.modes[(d.y-1)*d.mbWidth:]
	for x := d.x; x < d.mbWidth; x++ {
		above[x] = unknown
	}
	if d.x > 0 {
		above[d.x-1][modeRightBottom] = unknownMode
	}
}

// decodeMacroblock decodes the next macroblock.
func (d *decoder) decodeMacroblock() error {
	kind := int(min(d.r.Interleaved(), kindGray+1))
	switch {
	case d.picture == avutil.PictureI:
		kind += kindIntra4
	case d.picture == avutil.PictureB && kind >= 4:
		kind += 4
	}
	if kind > kindGray {
		return picture.Invalid("type of a macroblock")
	}
	mb, pattern := d.y*d.mbWidth+d.x, 0
	var err error
	switch {
	case kind == kindSkipped:
		err = d.copyMacroblock()
	case kind < kindIntra4:
		err = d.predictMotion(kind)
	case kind == kindIntra4 || kind == kindGray:
		err = d.readModes(kind == kindGray)
	default:
		// The types are the combinations of 4 modes, 3 patterns for the chroma, and 2 patterns for the luma.
		n := kind - kindIntra16
		d.wholeMode = [4]int{intra.WholeMean, intra.WholeVertical, intra.WholeHorizontal, intra.WholePlane}[n&3]
		if pattern = n >> 2 % 3 << 4; n >= 12 {
			pattern |= 15
		}
		err = d.limitWholeMode()
	}
	if err != nil {
		return err
	}
	isIntra, hasModes := kind >= kindIntra4, kind == kindIntra4 || kind == kindGray
	if isIntra && d.picture != avutil.PictureI {
		d.clearVectors(0)
		d.clearVectors(1)
	}
	if !hasModes {
		for i := range d.modes[mb] {
			d.modes[mb][i] = intra.Mean
		}
	}
	d.current.kinds[mb] = d.motionKind(kind)
	if kind == kindSkipped && d.picture == avutil.PictureP {
		return nil
	}
	d.coded = 0
	if pattern, err = d.readCoefficients(pattern, isIntra, hasModes); err != nil {
		return err
	}
	if kind != kindSkipped || pattern != 0 {
		d.paint(pattern, isIntra, hasModes, kind == kindGray)
	}
	return nil
}

// motionKind returns the type of the motion that a B-picture uses for a macroblock. It is an index for [partSizes] or [noMotion].
//
// Parameters:
//   - kind: the type of the macroblock.
func (d *decoder) motionKind(kind int) int8 {
	switch {
	case !d.lowDelay && kind < kindIntra4:
		return int8(kind - 1)
	case !d.lowDelay:
		return noMotion
	}
	// A stream without B-pictures can have one only by mistake. The numbers are from FFmpeg.
	switch {
	case kind == kindIntra4 || kind == kindGray:
		return 1
	case kind > kindIntra4:
		return 2
	default:
		return 6
	}
}

// predictMotion reads the motion vectors of a macroblock and predicts its pixels.
//
// Parameters:
//   - kind: the type of the macroblock.
func (d *decoder) predictMotion(kind int) error {
	unit := fullPixels
	if d.hasThird && d.hasHalf != d.r.Flag() {
		unit = thirdPixels
	} else if d.hasHalf && d.hasThird != d.r.Flag() {
		unit = halfPixels
	}
	if d.picture != avutil.PictureB {
		return d.moveMacroblock(kind-1, unit, 0, blocks.Put)
	}
	const forward, backward = 1, 2 // The other type has the two directions.
	mode := blocks.Put
	if kind != backward {
		if err := d.moveMacroblock(0, unit, 0, blocks.Put); err != nil {
			return err
		}
		mode = blocks.Average
	} else {
		d.clearVectors(0)
	}
	if kind == forward {
		d.clearVectors(1)
		return nil
	}
	return d.moveMacroblock(0, unit, 1, mode)
}

// modeChoices has the two numbers in a code for the modes of two blocks. Each number is an index in [likelyModes].
var modeChoices = [25][2]uint8{
	{0, 0},
	{1, 0}, {0, 1},
	{0, 2}, {1, 1}, {2, 0},
	{3, 0}, {2, 1}, {1, 2}, {0, 3},
	{0, 4}, {1, 3}, {2, 2}, {3, 1}, {4, 0},
	{4, 1}, {3, 2}, {2, 3}, {1, 4},
	{2, 4}, {3, 3}, {4, 2},
	{4, 3}, {3, 4},
	{4, 4},
}

// likelyModes has the modes of a block in the sequence of their probability. The indexes are the mode of the block above plus one,
// and the mode of the block to the left plus one.
var likelyModes = [6][6][5]int8{
	{{2, -1, -1, -1, -1}, {2, 1, -1, -1, -1}, {1, 2, -1, -1, -1}, {2, 1, -1, -1, -1}, {1, 2, -1, -1, -1}, {1, 2, -1, -1, -1}},
	{{0, 2, -1, -1, -1}, {0, 2, 1, 4, 3}, {0, 1, 2, 4, 3}, {0, 2, 1, 4, 3}, {2, 0, 1, 3, 4}, {0, 4, 2, 1, 3}},
	{{2, 0, -1, -1, -1}, {2, 1, 0, 4, 3}, {1, 2, 4, 0, 3}, {2, 1, 0, 4, 3}, {2, 1, 4, 3, 0}, {1, 2, 4, 0, 3}},
	{{2, 0, -1, -1, -1}, {2, 0, 1, 4, 3}, {1, 2, 0, 4, 3}, {2, 1, 0, 4, 3}, {2, 1, 3, 4, 0}, {2, 4, 1, 0, 3}},
	{{0, 2, -1, -1, -1}, {0, 2, 1, 3, 4}, {1, 2, 3, 0, 4}, {2, 0, 1, 3, 4}, {2, 1, 3, 0, 4}, {2, 0, 4, 3, 1}},
	{{0, 2, -1, -1, -1}, {0, 2, 4, 1, 3}, {1, 4, 2, 0, 3}, {4, 2, 0, 1, 3}, {2, 0, 1, 4, 3}, {4, 2, 1, 0, 3}},
}

// errMode shows that a prediction mode is not correct.
var errMode = picture.Invalid("prediction mode")

// readModes reads the prediction modes of the 4x4 blocks.
//
// Parameters:
//   - isGray: tells if all blocks have the same mode, which is not in the stream.
func (d *decoder) readModes(isGray bool) error {
	mb, modes := d.y*d.mbWidth+d.x, &d.blockModes
	if isGray {
		for i := range d.modes[mb] {
			d.modes[mb][i] = intra.Mean
		}
		return nil
	}
	for i := range 4 {
		modes[0][1+i], modes[1+i][0] = unknownMode, unknownMode
		if d.y > 0 {
			modes[0][1+i] = d.modes[mb-d.mbWidth][i]
		}
		if d.x > 0 {
			modes[1+i][0] = d.modes[mb-1][modeRightTop-i]
		}
	}
	for i := range 8 {
		code := d.r.Interleaved()
		if code >= uint32(len(modeChoices)) {
			return errMode
		}
		// A code has the modes of two adjacent blocks. The sequence is the same as that of the blocks with 8x8 pixels.
		x, y := 1+i>>1&1*2, 1+i&1+i>>2*2
		for j, choice := range modeChoices[code] {
			mode := likelyModes[modes[y-1][x+j]+1][modes[y][x+j-1]+1][choice]
			if mode == unknownMode {
				return errMode
			}
			modes[y][x+j] = mode
		}
	}
	saved := &d.modes[mb]
	copy(saved[:4], modes[4][1:])
	saved[4], saved[5], saved[6] = modes[3][4], modes[2][4], modes[1][4]
	// The original decoder ignores an incorrect mode at the start of a slice, because the pixels are in the memory.
	if !d.limitModes() && (d.x == 0 || d.y == 0) {
		return errMode
	}
	return nil
}

// limitModes changes the modes of the blocks at the edges if a neighbor is not available. The result is false if a mode is not
// possible.
func (d *decoder) limitModes() bool {
	if d.blockModes[0][1] == unknownMode {
		for i := range 4 {
			switch mode := &d.blockModes[1][1+i]; *mode {
			case intra.Mean:
				*mode = intra.MeanLeft
			case intra.Horizontal, intra.HorizontalUp:
			default:
				return false
			}
		}
	}
	if d.blockModes[1][0] == unknownMode {
		for i := range 4 {
			switch mode := &d.blockModes[1+i][1]; *mode {
			case intra.Mean:
				*mode = intra.MeanTop
			case intra.MeanLeft:
				*mode = intra.Middle
			case intra.Vertical, intra.DownLeft, intra.VerticalLeft:
			default:
				return false
			}
		}
	}
	return true
}

// limitWholeMode is [decoder.limitModes] for a macroblock with one mode. It uses the edges of the picture and not of the slice.
func (d *decoder) limitWholeMode() error {
	needsLeft := d.wholeMode == intra.WholeHorizontal || d.wholeMode == intra.WholePlane
	needsTop := d.wholeMode == intra.WholeVertical || d.wholeMode == intra.WholePlane
	if needsLeft && d.x == 0 || needsTop && d.y == 0 {
		return errMode
	}
	if d.wholeMode == intra.WholeMean {
		d.wholeMode = d.meanMode()
	}
	return nil
}

// meanMode returns the mode for the mean of the available pixels around a macroblock.
func (d *decoder) meanMode() int {
	switch {
	case d.x > 0 && d.y > 0:
		return intra.WholeMean
	case d.x > 0:
		return intra.WholeMeanLeft
	case d.y > 0:
		return intra.WholeMeanTop
	default:
		return intra.WholeMiddle
	}
}

// These are the patterns of the coded blocks for each code. Bits 0 to 3 are for the luma, and bits 4 and 5 are for the chroma.
var (
	intraPatterns = [48]uint8{
		47, 31, 15, 0, 23, 27, 29, 30, 7, 11, 13, 14, 39, 43, 45, 46, 16, 3, 5, 10, 12, 19, 21, 26,
		28, 35, 37, 42, 44, 1, 2, 4, 8, 17, 18, 20, 24, 6, 9, 22, 25, 32, 33, 34, 36, 40, 38, 41,
	}
	interPatterns = [48]uint8{
		0, 16, 1, 2, 4, 8, 32, 3, 5, 10, 12, 15, 47, 7, 11, 13, 14, 6, 9, 31, 35, 37, 42, 44,
		33, 34, 36, 40, 39, 43, 45, 46, 17, 18, 20, 24, 19, 21, 26, 28, 23, 27, 29, 30, 22, 25, 38, 41,
	}
)

// readCoefficients reads the quantizer and the coefficients of a macroblock. It returns the pattern of the coded blocks.
//
// Parameters:
//   - pattern: the pattern of the coded blocks if the prediction is for 16x16 pixels. For other macroblocks it is in the stream.
//   - isIntra: tells if the macroblock has no motion.
//   - hasModes: tells if the prediction is for 4x4 pixels.
func (d *decoder) readCoefficients(pattern int, isIntra, hasModes bool) (int, error) {
	isWhole := isIntra && !hasModes
	if !isWhole {
		code := d.r.Interleaved()
		if code >= uint32(len(intraPatterns)) {
			return 0, picture.Invalid("pattern of the coded blocks")
		}
		if pattern = int(interPatterns[code]); isIntra {
			pattern = int(intraPatterns[code])
		}
	}
	if isWhole || d.picture != avutil.PictureI && d.changesQuantizer && pattern != 0 {
		change, ok := d.r.SignedInterleaved()
		if d.quantizer += change; !ok || d.quantizer < 0 || d.quantizer >= len(scales) {
			return 0, picture.Invalid("quantizer")
		}
	}
	first, sequence := 0, &zigzag
	if isWhole {
		first = 1
		d.means = [16]int16{}
		if !d.readBlock(d.means[:], 0, &zigzag) {
			return 0, errCoefficients
		}
	} else if isIntra && d.quantizer < 24 {
		sequence = &double
	}
	for i := range 16 {
		if pattern>>(i>>2)&1 == 0 {
			continue
		}
		n := i
		if isWhole {
			// The four blocks of a part are in rows.
			n = i&1 | i>>2&1<<1 | i&2<<1 | i>>2&2<<2
		}
		if !d.readCodedBlock(n, first, sequence) {
			return 0, errCoefficients
		}
	}
	if pattern>>4 == 0 {
		return pattern, nil
	}
	for plane := range 2 {
		if !d.readBlock(d.coefficients[(chromaStart+16*plane)*blockSize:], 0, &means) {
			return 0, errCoefficients
		}
	}
	for plane := range 2 {
		for i := range 4 {
			if pattern&0x20 != 0 && !d.readCodedBlock(chromaStart+16*plane+i, 1, &zigzag) {
				return 0, errCoefficients
			}
		}
	}
	d.spreadChromaMeans()
	return pattern, nil
}

// errCoefficients shows that a coefficient is not correct.
var errCoefficients = picture.Invalid("coefficient")

// readCodedBlock reads the coefficients of a block and keeps the information that the block has coefficients.
//
// Parameters:
//   - n: the number of the block.
//   - first, s: refer to [decoder.readBlock].
func (d *decoder) readCodedBlock(n, first int, s *scan) bool {
	d.coded |= 1 << n
	return d.readBlock(d.coefficients[n*blockSize:][:blockSize], first, s)
}

// paint makes the pixels of the macroblock from the prediction and the coefficients.
//
// Parameters:
//   - pattern, isIntra, hasModes: refer to [decoder.readCoefficients].
//   - isGray: refer to [decoder.readModes].
func (d *decoder) paint(pattern int, isIntra, hasModes, isGray bool) {
	f := d.current.Frame
	stride := f.Linesize[0]
	at := macroblockSize * (d.y*stride + d.x)
	offset := func(n, stride int) int { return 4 * (n&1 + n>>2&1*2 + (n>>1&1+n>>3*2)*stride) }
	if isIntra {
		mode := d.meanMode()
		if isGray {
			mode = intra.WholeMiddle
		}
		for plane := 1; plane < 3; plane++ {
			stride := f.Linesize[plane]
			intra.PredictChroma(mode, f.Data[plane], macroblockSize/2*(d.y*stride+d.x), stride, 8, 255)
		}
	}
	switch {
	case hasModes:
		for n := range 16 {
			x, y := n&1+n>>2&1*2, n>>1&1+n>>3*2
			mode := intra.Middle
			if !isGray {
				mode = int(d.blockModes[1+y][1+x])
			}
			at := at + offset(n, stride)
			predict4x4(mode, f.Data[0], at, stride)
			if d.coded>>n&1 != 0 {
				d.addBlock(f.Data[0][at:], stride, n, d.quantizer, 0, false)
			}
		}
	default:
		if isIntra {
			predict16x16(d.wholeMode, f.Data[0], at, stride)
			d.spreadMeans()
		}
		for n := range 16 {
			const scale = 1538 // The scale for the mean values, which have a transform of their own.
			if mean := int32(d.coefficients[n*blockSize]); mean != 0 || d.coded>>n&1 != 0 {
				d.addBlock(f.Data[0][at+offset(n, stride):], stride, n, d.quantizer, scale*mean, isIntra)
			}
		}
	}
	if pattern>>4 == 0 {
		return
	}
	quantizer := chromaQuantizers[d.quantizer]
	for plane := 1; plane < 3; plane++ {
		stride := f.Linesize[plane]
		at := macroblockSize / 2 * (d.y*stride + d.x)
		for i := range 4 {
			n := chromaStart + 16*(plane-1) + i
			if mean := int32(d.coefficients[n*blockSize]); mean != 0 || d.coded>>n&1 != 0 {
				d.addBlock(f.Data[plane][at+4*(i&1+i>>1*stride):], stride, n, quantizer, int32(scales[quantizer])*(mean>>3)/2, true)
			}
		}
	}
}

// chromaQuantizers has the quantizer of the chroma for each quantizer of the luma.
var chromaQuantizers = [32]int{
	0, 1, 2, 3, 4, 5, 6, 7, 8, 9, 10, 11, 12, 13, 14, 15, 16, 17, 17, 18, 19, 20, 20, 21, 22, 22, 23, 23, 24, 24, 25, 25,
}

// spreadChromaMeans calculates the mean values of the chroma blocks from their transform.
func (d *decoder) spreadChromaMeans() {
	const scale = 8
	for plane := range 2 {
		v := d.coefficients[(chromaStart+16*plane)*blockSize:][:4*blockSize]
		a, b, c, e := int32(v[0]), int32(v[blockSize]), int32(v[2*blockSize]), int32(v[3*blockSize])
		v[0], v[blockSize] = int16(scale*(a+b+c+e)), int16(scale*(a-b+c-e))
		v[2*blockSize], v[3*blockSize] = int16(scale*(a+b-c-e)), int16(scale*(a-b-c+e))
	}
}

// predict4x4 predicts a block. One mode of the codec is different from H.264.
//
// Parameters: refer to [intra.Predict4x4].
func predict4x4(mode int, pix []byte, at, stride int) {
	if mode != intra.DownLeft {
		intra.Predict4x4(mode, pix, at, stride, true, 128)
		return
	}
	// The diagonals of the block have the mean of a pixel above and a pixel to the left.
	var diagonals [7]byte
	for i := range diagonals {
		j := min(1+i, 3)
		diagonals[i] = byte((int(pix[at-stride+j]) + int(pix[at+j*stride-1])) >> 1)
	}
	for y := range 4 {
		copy(pix[at+y*stride:][:4], diagonals[y:])
	}
}

// predict16x16 predicts the luma of a macroblock. The plane has a different rounding from H.264, and its two slopes are exchanged.
//
// Parameters: refer to [intra.Predict16x16].
func predict16x16(mode int, pix []byte, at, stride int) {
	if mode != intra.WholePlane {
		intra.Predict16x16(mode, pix, at, stride, 255)
		return
	}
	horizontal, vertical := intra.SlopeSums(pix, at, stride, macroblockSize, macroblockSize)
	intra.DrawPlane(pix, at, stride, macroblockSize, macroblockSize, 5*(vertical/4)/16, 5*(horizontal/4)/16, 255)
}
