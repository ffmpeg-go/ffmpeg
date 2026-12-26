// H.263 macroblocks
// Copyright (c) 2000, 2001 Fabrice Bellard
// Copyright (c) 2001 Juan J. Sierralta P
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

// Ported to Go from libavcodec/ituh263dec.c, libavcodec/h263dec.c and libavcodec/h263data.c in FFmpeg 9.1.

package mpegdec

import (
	"math/bits"
	"sync"

	"github.com/avsuite-go/ffmpeg/avcodec"
	"github.com/avsuite-go/ffmpeg/avcodec/blocks"
	"github.com/avsuite-go/ffmpeg/avcodec/mpegtables"
	"github.com/avsuite-go/ffmpeg/avcodec/picture"
	"github.com/avsuite-go/ffmpeg/avutil"
	"github.com/avsuite-go/ffmpeg/internal/bitio"
)

// These are the bits in the type of a macroblock of a P-picture. The two lowest bits are the pattern of the chroma blocks.
const (
	typeIntra     = 4
	typeQuantizer = 8
	typeFour      = 16
	typeStuffing  = 20
)

// These are the types of a macroblock of an I-picture.
const (
	intraTypeQuantizer = 4
	intraTypeStuffing  = 8
)

// noVector is the result of [h263.readVector] for a damaged vector.
const noVector = 0xFFFF

// bothTypes has the types of the macroblocks in a B-picture. The first one is the filler.
var bothTypes = [...]struct {
	kind kind
	code mpegtables.Code
}{
	{0, mpegtables.Code{Bits: 1, Length: 10}},
	{kindDirect, mpegtables.Code{Bits: 1, Length: 1}},
	{kindDirect | kindPattern, mpegtables.Code{Bits: 3, Length: 3}},
	{kindDirect | kindPattern | kindQuantizer, mpegtables.Code{Bits: 1, Length: 5}},
	{kindForward, mpegtables.Code{Bits: 4, Length: 4}},
	{kindForward | kindPattern, mpegtables.Code{Bits: 5, Length: 4}},
	{kindForward | kindPattern | kindQuantizer, mpegtables.Code{Bits: 6, Length: 6}},
	{kindBackward, mpegtables.Code{Bits: 2, Length: 4}},
	{kindBackward | kindPattern, mpegtables.Code{Bits: 3, Length: 4}},
	{kindBackward | kindPattern | kindQuantizer, mpegtables.Code{Bits: 7, Length: 6}},
	{kindForward | kindBackward, mpegtables.Code{Bits: 4, Length: 6}},
	{kindForward | kindBackward | kindPattern, mpegtables.Code{Bits: 5, Length: 6}},
	{kindForward | kindBackward | kindPattern | kindQuantizer, mpegtables.Code{Bits: 1, Length: 6}},
	{kindIntra | kindPattern, mpegtables.Code{Bits: 1, Length: 7}},
	{kindIntra | kindPattern | kindQuantizer, mpegtables.Code{Bits: 1, Length: 8}},
}

// bothPatternCodes has the codes for the pattern of the chroma blocks in a B-picture.
var bothPatternCodes = [4]mpegtables.Code{{Bits: 0, Length: 1}, {Bits: 2, Length: 2}, {Bits: 7, Length: 3}, {Bits: 6, Length: 3}}

// These are the codes of the macroblock layer.
var (
	intraTypes   = sync.OnceValue(func() *bitio.VLC { return bitio.MustVLC(6, mpegtables.List(mpegtables.IntraTypeCodes[:])) })
	interTypes   = sync.OnceValue(func() *bitio.VLC { return bitio.MustVLC(7, mpegtables.List(mpegtables.InterTypeCodes[:])) })
	lumaPatterns = sync.OnceValue(func() *bitio.VLC { return bitio.MustVLC(6, mpegtables.List(mpegtables.LumaPatternCodes[:])) })
	vectorCodes  = sync.OnceValue(func() *bitio.VLC { return bitio.MustVLC(9, mpegtables.List(mpegtables.VectorCodes[:])) })
	bothTypeVLC  = sync.OnceValue(func() *bitio.VLC {
		codes := make([]mpegtables.Code, len(bothTypes))
		for i, t := range bothTypes {
			codes[i] = t.code
		}
		return bitio.MustVLC(6, mpegtables.List(codes))
	})
	bothPatterns = sync.OnceValue(func() *bitio.VLC { return bitio.MustVLC(3, mpegtables.List(bothPatternCodes[:])) })
)

// quantizerSteps has the changes of the quantizer.
var quantizerSteps = [4]int{-1, -2, 1, 2}

// modifiedQuantizers has the next quantizer for each quantizer in the modified mode of H.263+.
var modifiedQuantizers = [2][32]uint8{
	{0, 3, 1, 2, 3, 4, 5, 6, 7, 8, 9, 9, 10, 11, 12, 13, 14, 15, 16, 17, 18, 18, 19, 20, 21, 22, 23, 24, 25, 26, 27, 28},
	{0, 2, 3, 4, 5, 6, 7, 8, 9, 10, 11, 13, 14, 15, 16, 17, 18, 19, 20, 21, 22, 24, 25, 26, 27, 28, 29, 30, 31, 31, 31, 26},
}

// These are the modes for a P-picture that also has the data of a B-picture. The decoder ignores the B-picture.
const (
	bothFramesOld      = 1 // H.263 annex G.
	bothFramesIntel    = 2
	bothFramesImproved = 3 // H.263+ annex M.
)

// h263 is the decoder for H.263 and H.263+. The other codecs with the same macroblock layer embed it.
type h263 struct {
	decoder

	// These are the modes of the picture.
	hasLongVectors    bool // The old mode for vectors that point out of the picture.
	hasFreeVectors    bool // The same mode in H.263+.
	alternatesInter   bool // An inter block can have the codes of the advanced intra mode.
	modifiesQuantizer bool
	hasSlices         bool // The groups of macroblocks can start at each macroblock.
	hasCustomClock    bool
	bothFrames        int
	groupRows         int // The number of macroblock rows in a group.
	number            int // The number of the picture.
	lastTime          int // The number of the last picture that is not a B-picture.
	isHalfWide        bool

	remaining int // The number of macroblocks in the slice, for RealVideo 1.

	// These functions replace a part of the block layer.
	readEscape func(r *bitio.Reader) (run, level int)
	readMean   func(n int) (mean int, ok bool)
}

// openH263 returns a decoder for H.263.
//
// Parameters: refer to [avcodec.DecoderDescriptor].
func openH263(stream *avcodec.Parameters, _ *avutil.Options) (avcodec.Decoder, error) {
	d := new(h263)
	d.initializeH263(stream, d)
	d.Stream.PixelFormat = avutil.PixelNone // The first correct header gives the format.
	d.Stream.Color.Location = avutil.ChromaCenter
	return d, nil
}

// initializeH263 prepares the parts for H.263.
//
// Parameters: refer to [decoder.initialize].
func (d *h263) initializeH263(stream *avcodec.Parameters, self format) {
	d.initialize(stream, self)
	d.readEscape, d.readMean = readEscape, d.readUsualMean
	tag := d.Tag()
	d.isHalfWide = (tag == "L263" || tag == "S263") && len(stream.Extradata) == 56 && stream.Extradata[0] == 1
}

// readMacroblock implements [format].
func (d *h263) readMacroblock() result {
	var both int // The pattern of the blocks in the B-picture.
	vectors := 0 // The number of the vectors for the B-picture.
	var pattern int
	r := &d.r
	switch d.picture {
	case avutil.PictureP:
		for {
			if r.Flag() {
				d.skip(d.overlaps || d.filters)
				return d.endMacroblock()
			}
			if pattern = int(r.VLC(interTypes())); pattern != typeStuffing {
				break
			}
		}
		if pattern < 0 {
			return resultError
		}
		d.clearBlocks()
		hasQuantizer := pattern&typeQuantizer != 0
		if d.intra = pattern&typeIntra != 0; d.intra {
			return d.readIntra(pattern&3, hasQuantizer)
		}
		if d.bothFrames != 0 && r.Flag() {
			both, vectors = d.readBothMode()
		}
		hasFour := pattern&typeFour != 0
		luma := int(r.VLC(lumaPatterns()))
		if luma < 0 {
			return resultError
		}
		pattern = d.interPattern(pattern&3, luma)
		if hasQuantizer {
			d.readQuantizer()
		}
		if !d.readVectors(hasFour) {
			return resultError
		}
	case avutil.PictureB:
		d.setVectors(0, point{})
		d.setVectors(1, point{})
		var i int32
		for i == 0 {
			if i = r.VLC(bothTypeVLC()); i < 0 {
				return resultError
			}
		}
		k := bothTypes[i].kind
		d.intra = k.has(kindIntra)
		if k.has(kindPattern) {
			d.clearBlocks()
			pattern = int(r.VLC(bothPatterns()))
			if d.intra {
				return d.readIntra(pattern, k.has(kindQuantizer))
			}
			luma := int(r.VLC(lumaPatterns()))
			if luma < 0 {
				return resultError
			}
			pattern = d.interPattern(pattern, luma)
		}
		if k.has(kindQuantizer) {
			d.readQuantizer()
		}
		if k.has(kindDirect) {
			d.setDirect()
		} else if !d.readBothVectors(k) {
			return resultError
		}
		d.current.kinds[d.mb] = k
	default:
		for {
			if pattern = int(r.VLC(intraTypes())); pattern != intraTypeStuffing {
				break
			}
		}
		if pattern < 0 {
			return resultError
		}
		d.clearBlocks()
		d.intra = true
		return d.readIntra(pattern&3, pattern&intraTypeQuantizer != 0)
	}
	return d.readBlocks(pattern, both, vectors)
}

// readIntra reads an intra macroblock after its type.
//
// Parameters:
//   - chroma: the pattern of the chroma blocks.
//   - hasQuantizer: the macroblock changes the quantizer.
func (d *h263) readIntra(chroma int, hasQuantizer bool) result {
	d.current.kinds[d.mb] = kindIntra
	d.predictsAC = d.advancedIntra && d.r.Flag()
	if d.predictsAC {
		d.current.kinds[d.mb] |= kindACPredicted
		d.fromLeft = d.r.Flag()
	}
	var both, vectors int
	if d.bothFrames != 0 && d.r.Flag() {
		both, vectors = d.readBothMode()
	}
	luma := int(d.r.VLC(lumaPatterns()))
	if luma < 0 {
		return resultError
	}
	if hasQuantizer {
		d.readQuantizer()
	}
	if d.bothFrames != 0 {
		vectors++
	}
	return d.readBlocks(luma<<2|chroma, both, vectors)
}

// readBlocks reads the coefficients of a macroblock.
//
// Parameters:
//   - pattern: the blocks with coefficients. The highest of the 6 bits is for the first block.
//   - both: the same for the blocks of the B-picture.
//   - vectors: the number of vectors for the B-picture.
func (d *h263) readBlocks(pattern, both, vectors int) result {
	for range 2 * vectors {
		d.readVectorPart(0, 1)
	}
	for n := range d.blocks {
		if !d.readBlock(&d.blocks[n], n, pattern<<n&32 != 0) {
			return resultError
		}
	}
	if d.bothFrames != 0 && !d.skipBlocks(both) {
		return resultError
	}
	if d.overlaps && !d.intra && d.picture == avutil.PictureP && d.x+1 < d.mbWidth && d.remaining != 1 {
		d.readAhead()
	}
	return d.endMacroblock()
}

// endMacroblock looks for the end of the slice.
func (d *h263) endMacroblock() result {
	left := d.r.Left()
	if left < 0 {
		return resultError
	}
	// The next group starts with 16 zero bits. At the end of the data, fewer zero bits are sufficient.
	if d.r.Peek(16) == 0 {
		return resultEnd
	}
	return resultNext
}

// interPattern returns the pattern of an inter macroblock.
//
// Parameters:
//   - chroma: the pattern of the chroma blocks.
//   - luma: the code for the pattern of the luma blocks.
func (d *h263) interPattern(chroma, luma int) int {
	if !d.alternatesInter || chroma != 3 {
		luma ^= 15
	}
	return luma<<2 | chroma
}

// readQuantizer reads a change of the quantizer.
func (d *h263) readQuantizer() {
	switch {
	case !d.modifiesQuantizer:
		d.setQuantizer(d.quantizer + quantizerSteps[d.r.Bits(2)])
	case d.r.Flag():
		d.setQuantizer(int(modifiedQuantizers[d.r.Bit()][d.quantizer]))
	default:
		d.setQuantizer(int(d.r.Bits(5)))
	}
}

// readBothMode reads the mode of the macroblock in the B-picture.
//
// It returns the pattern of its blocks and the number of its vectors.
func (d *h263) readBothMode() (pattern, vectors int) {
	hasPattern := false
	vectors = 1
	if d.bothFrames == bothFramesImproved {
		mode := 1
		for mode < 5 && d.r.Flag() {
			mode++
		}
		hasPattern, vectors = mode&1 != 0, mode>>1&1
	} else if hasPattern = d.r.Flag(); hasPattern && d.bothFrames == bothFramesIntel && d.r.Flag() {
		vectors = 0
	}
	if hasPattern {
		pattern = int(d.r.Bits(6))
	}
	return pattern, vectors
}

// skipBlocks reads the blocks of the B-picture and ignores them. The result is false if a block is damaged.
//
// Parameters:
//   - pattern: refer to [h263.readBlocks].
func (d *h263) skipBlocks(pattern int) bool {
	intra, last := d.intra, d.last
	d.intra = false
	for n := range 6 {
		var ignored blocks.Block
		if !d.readBlock(&ignored, n, pattern<<n&32 != 0) {
			return false
		}
	}
	d.intra, d.last = intra, last
	return true
}

// readVectors reads the vectors of a macroblock in a P-picture.
//
// Parameters:
//   - hasFour: the macroblock has a vector for each luma block.
func (d *h263) readVectors(hasFour bool) bool {
	if !hasFour {
		d.current.kinds[d.mb] = kindForward
		v, ok := d.readFullVector(0)
		if ok {
			d.vectors[0][0] = v
		}
		return ok
	}
	d.parts, d.current.kinds[d.mb] = kindFour, kindFour|kindForward
	for n := range 4 {
		v, ok := d.readPartVector(n, 0)
		if !ok {
			return false
		}
		d.vectors[0][n], d.current.vectors[0][d.at[n]] = v, v.vector()
	}
	return true
}

// readFullVector reads the vector of a macroblock.
//
// Parameters:
//   - direction: 0 for forward, and 1 for backward.
func (d *h263) readFullVector(direction int) (point, bool) { return d.readPartVector(0, direction) }

// readPartVector reads the vector of a block with its prediction. The result is false if it is damaged.
//
// Parameters:
//   - n: the number of the block.
//   - direction: 0 for forward, and 1 for backward.
func (d *h263) readPartVector(n, direction int) (point, bool) {
	prediction := d.predictVector(n, direction)
	v := d.readVector(prediction)
	if v.x == noVector || v.y == noVector {
		return v, false
	}
	return v, true
}

// readBothVectors reads the vectors of a macroblock in a B-picture. The result is false if they are damaged.
//
// Parameters:
//   - k: the type of the macroblock.
func (d *h263) readBothVectors(k kind) bool {
	d.forward, d.backward = false, false
	for direction, has := range [2]bool{k.has(kindForward), k.has(kindBackward)} {
		if !has {
			continue
		}
		if direction == 0 {
			d.forward = true
		} else {
			d.backward = true
		}
		v, ok := d.readFullVector(direction)
		if !ok {
			return false
		}
		d.vectors[direction][0] = v
		d.setVectors(direction, v)
	}
	return true
}

// setDirect calculates the vectors of a macroblock in a B-picture from those of the subsequent picture.
func (d *h263) setDirect() {
	d.forward, d.backward, d.parts = true, true, kindFour
	p := d.next
	if d.Tag() == "U263" && p.frame.Picture == avutil.PictureI {
		p = d.previous
	}
	hasFour := p.kinds[d.mb].has(kindFour)
	for n := range 4 {
		at := d.at[0]
		if hasFour {
			at = d.at[n]
		}
		d.vectors[0][n], d.vectors[1][n] = d.current.divideVector(p.vectors[0][at].point())
	}
}

// readVector reads a vector. A part of it is noVector if the code is damaged.
//
// Parameters:
//   - prediction: the prediction of the vector.
func (d *h263) readVector(prediction point) point {
	if !d.hasFreeVectors {
		return point{d.readVectorPart(prediction.x, 1), d.readVectorPart(prediction.y, 1)}
	}
	v := point{d.readFreePart(prediction.x), d.readFreePart(prediction.y)}
	if v.x-prediction.x == 1 && v.y-prediction.y == 1 {
		d.r.Skip(1) // This bit prevents a start code.
	}
	return v
}

// readVectorPart reads one part of a vector.
//
// Parameters:
//   - prediction: the prediction.
//   - size: the number of the additional bits plus one.
func (d *h263) readVectorPart(prediction, size int) int {
	v := int(d.r.VLC(vectorCodes()))
	if v == 0 {
		return prediction
	}
	if v < 0 {
		return noVector
	}
	isNegative := d.r.Flag()
	if shift := size - 1; shift > 0 {
		v = (v-1)<<shift | int(d.r.Bits(shift)) + 1
	}
	if isNegative {
		v = -v
	}
	v += prediction
	if !d.hasLongVectors {
		unused := bits.UintSize - 5 - size
		return v << unused >> unused
	}
	if prediction < -31 && v < -63 {
		v += 64
	}
	if prediction > 32 && v > 63 {
		v -= 64
	}
	return v
}

// readFreePart reads one part of a vector in the mode of H.263+ for vectors without a limit.
//
// Parameters:
//   - prediction: the prediction.
func (d *h263) readFreePart(prediction int) int {
	if d.r.Flag() {
		return prediction
	}
	code := 2 + int(d.r.Bit())
	for d.r.Flag() {
		if code = code<<1 | int(d.r.Bit()); code >= 1<<15 {
			return noVector
		}
	}
	if code&1 != 0 {
		return prediction - code>>1
	}
	return prediction + code>>1
}

// readAhead reads the vectors of the subsequent macroblock. The overlapped blocks of the current one need them.
func (d *h263) readAhead() {
	r, x, y := d.r, d.x, d.y
	d.goTo(x+1, y)
	d.readNextVectors()
	d.goTo(x, y)
	d.r = r
}

// readNextVectors reads the type and the vectors of a macroblock and stores them in the picture.
func (d *h263) readNextVectors() {
	code := typeStuffing
	for code == typeStuffing {
		if d.r.Flag() {
			d.setVectors(0, point{})
			d.current.kinds[d.mb] = kindSkip | kindForward
			return
		}
		code = int(d.r.VLC(interTypes()))
	}
	if code&typeIntra != 0 {
		d.current.kinds[d.mb] = kindIntra
		return
	}
	d.r.VLC(lumaPatterns())
	if code&typeQuantizer != 0 {
		switch {
		case !d.modifiesQuantizer:
			d.r.Skip(2)
		case d.r.Flag():
			d.r.Skip(1)
		default:
			d.r.Skip(5)
		}
	}
	if code&typeFour == 0 {
		d.current.kinds[d.mb] = kindForward
		v, _ := d.readFullVector(0)
		d.setVectors(0, v)
		return
	}
	d.current.kinds[d.mb] = kindFour | kindForward
	for n := range 4 {
		v, _ := d.readPartVector(n, 0)
		d.current.vectors[0][d.at[n]] = v.vector()
	}
}

// readBlock reads the coefficients of a block. The result is false if it is damaged.
//
// Parameters:
//   - b: gets the coefficients.
//   - n: the number of the block.
//   - isCoded: the block has coefficients.
func (d *h263) readBlock(b *blocks.Block, n int, isCoded bool) bool {
	table, order := interRuns(), &mpegtables.ZigzagOrder
	multiplier := 2 * d.quantizerOf(n)
	offset := (multiplier/2 - 1) | 1
	isAdvanced := d.intra && d.advancedIntra
	at := -1 // The position of the last coefficient.
	switch {
	case isAdvanced:
		if !isCoded {
			d.predictCoefficients(b, n)
			d.last[n] = 0
			return true
		}
		// The prediction needs the levels without the scale.
		table, multiplier, offset = advancedRuns(), 1, 0
		if d.predictsAC {
			if order = &mpegtables.HorizontalOrder; d.fromLeft {
				order = &mpegtables.AlternateOrder
			}
		}
	case d.intra:
		mean, ok := d.readMean(n)
		if !ok {
			return false
		}
		b[0] = int16(mean * d.meanScale(n))
		at = 0
	}
	if !isCoded {
		d.last[n] = at
		return true
	}
	start, last := d.r, at
	at, ok := d.readRuns(table, order, b, at, multiplier, offset)
	if at > 63 && d.alternatesInter && !d.intra {
		// The block has the codes of the advanced intra mode.
		d.r = start
		clear(b[:])
		at, ok = d.readRuns(advancedRuns(), order, b, last, multiplier, offset)
	}
	if !ok {
		return false
	}
	if isAdvanced {
		d.predictCoefficients(b, n)
	}
	d.last[n] = at
	return true
}

// readRuns reads the codes of a block. It returns the position of the last coefficient, and false if the block is damaged. The
// position is more than 63 if there are too many coefficients.
//
// Parameters:
//   - table: the codes.
//   - order: the position of each coefficient.
//   - b: gets the coefficients.
//   - at: the position of the last coefficient before the codes.
//   - multiplier, offset: refer to [scale].
func (d *h263) readRuns(table *runTable, order *[64]uint8, b *blocks.Block, at, multiplier, offset int) (int, bool) {
	r := &d.r
	for {
		code := int(r.VLC(table.VLC))
		if code < 0 {
			return at, false
		}
		run, level := code&(lastRun|runMask), code>>levelShift
		if level == 0 {
			run, level = d.readEscape(r)
		} else if r.Flag() {
			level = -level
		}
		if at += run & runMask; at > 63 {
			return at, false
		}
		b[order[at]] = scale(level, multiplier, offset)
		if run&lastRun != 0 {
			return at, true
		}
	}
}

// readEscape reads the zeros and the level after the escape code. The zeros have the format of a [runTable].
//
// Parameters:
//   - r: the bitstream.
func readEscape(r *bitio.Reader) (run, level int) {
	run = escapedRun(r.Bits(7))
	if level = int(r.Signed(8)); level == -128 {
		level = int(r.Bits(5))
		level |= int(r.Signed(6)) << 5
	}
	return run, level
}

// escapedRun changes 7 bits after an escape code to the format of a [runTable].
//
// Parameters:
//   - code: the bits. The highest one is for the last coefficient.
func escapedRun(code uint32) int { return int(code>>6*lastRun | code&63 + 1) }

// readUsualMean reads the mean value of an intra block.
func (d *h263) readUsualMean(int) (int, bool) {
	mean := int(d.r.Bits(8))
	if mean == 255 {
		mean = 128
	}
	return mean, true
}

// predictCoefficients adds the prediction to a block in the advanced intra mode, and applies the scale.
//
// Parameters:
//   - b: the levels.
//   - n: the number of the block.
func (d *h263) predictCoefficients(b *blocks.Block, n int) {
	at, step := d.at[n], d.blockStride
	if n >= 4 {
		step = d.mbStride
	}
	left, above := int(d.means[at-1]), int(d.means[at-step])
	if d.isFirstLine && n != 3 {
		if n != 2 {
			above = 1024
		}
		if n != 1 && d.x == d.startX {
			left = 1024
		}
	}
	prediction := 1024
	switch {
	case d.predictsAC && d.fromLeft:
		if left != 1024 {
			for i := 1; i < 8; i++ {
				b[8*i] += d.edges[at-1][i]
			}
			prediction = left
		}
	case d.predictsAC:
		if above != 1024 {
			for i := 1; i < 8; i++ {
				b[i] += d.edges[at-step][8+i]
			}
			prediction = above
		}
	case left != 1024 && above != 1024:
		prediction = (left + above) >> 1
	case left != 1024:
		prediction = left
	default:
		prediction = above
	}
	if b[0] = int16(int(b[0])*d.meanScale(n) + prediction); b[0] < 0 {
		b[0] = 0
	} else {
		b[0] |= 1
	}
	d.means[at] = b[0]
	edges := &d.edges[at]
	for i := 1; i < 8; i++ {
		edges[i], edges[8+i] = b[8*i], b[i]
	}
	multiplier := int16(2 * d.quantizerOf(n))
	for i := 1; i < 64; i++ {
		b[i] *= multiplier
	}
}

// endPicture implements [format].
func (d *h263) endPicture() bool {
	if d.Stream.ID == avcodec.H263 {
		left := d.r.Left()
		if left >= 8 && left < 300 && d.picture == avutil.PictureI && d.r.Peek(8) == 0 {
			d.paddingScore += 32
		}
		if left >= 64 {
			end := d.r
			end.SetPosition(d.r.Position() + left - 64)
			if end.Bits64(64) == 0xCDCDCDCDFC7F0000 {
				d.paddingScore += 32
			}
		}
	}
	return d.decoder.endPicture()
}

// nextSlice implements [format].
func (d *h263) nextSlice(bool) bool {
	return d.findSlice(16+1+5+5, d.readGroup)
}

// findSlice looks for the start of a slice. A slice starts with 16 zero bits at the start of a byte.
//
// Parameters:
//   - least: the smallest number of bits after the start.
//   - read: reads the header of a slice. The result is false if there is no correct header.
func (d *decoder) findSlice(least int, read func() bool) bool {
	if d.r.Peek(16) == 0 && read() {
		return true
	}
	// The slice is not at its position. Search from the start of the last one.
	d.r = d.sliceStart
	d.r.Align()
	for ; d.r.Left() > least; d.r.Skip(8) {
		if d.r.Peek(16) != 0 {
			continue
		}
		start := d.r
		if read() {
			return true
		}
		d.r = start
	}
	return false
}

// readGroup reads the header of a group of macroblocks. The result is false if it is damaged.
func (d *h263) readGroup() bool {
	r := &d.r
	if r.Peek(16) != 0 {
		return false
	}
	r.Skip(16)
	left := min(r.Left(), 32)
	for ; left > 13 && !r.Flag(); left-- {
	}
	if left <= 13 {
		return false
	}
	if d.hasSlices {
		if !r.Flag() {
			return false
		}
		mb := d.readPosition()
		d.x, d.y = mb%d.mbWidth, mb/d.mbWidth
		if d.mbWidth*d.mbHeight > 1583 && !r.Flag() {
			return false
		}
		d.quantizer = int(r.Bits(5))
		if !r.Flag() {
			return false
		}
		r.Skip(2)
	} else {
		d.x, d.y = 0, d.groupRows*int(r.Bits(5))
		r.Skip(2)
		d.quantizer = int(r.Bits(5))
	}
	return d.y < d.mbHeight && d.quantizer != 0
}

// readPosition reads the number of a macroblock.
func (d *decoder) readPosition() int {
	return int(d.r.Bits(positionBits(newLayout(d.width, d.height))))
}

// positionBits returns the number of bits in the number of a macroblock.
//
// Parameters:
//   - l: the size of the picture.
func positionBits(l layout) int {
	last := l.mbWidth*l.mbHeight - 1
	for _, size := range [...]struct{ last, bits int }{{47, 6}, {98, 7}, {395, 9}, {1583, 11}, {6335, 13}} {
		if last <= size.last {
			return size.bits
		}
	}
	return 14
}

// setSize changes the size of the picture.
//
// Parameters:
//   - width, height: the size.
func (d *h263) setSize(width, height int) error {
	if avutil.CheckImageSize(width, height) != nil {
		return picture.Invalid("size")
	}
	d.width, d.height = width, height
	return nil
}
