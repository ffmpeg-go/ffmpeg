// The encoder for the chroma of macroblocks
// Copyright (C) 2003-2025 x264 project
//
// This file is part of ffmpeg-go.
//
// ffmpeg-go is free software; you can redistribute it and/or modify
// it under the terms of the GNU General Public License as published by
// the Free Software Foundation; either version 2 of the License, or
// (at your option) any later version.
//
// ffmpeg-go is distributed in the hope that it will be useful,
// but WITHOUT ANY WARRANTY; without even the implied warranty of
// MERCHANTABILITY or FITNESS FOR A PARTICULAR PURPOSE.  See the
// GNU General Public License for more details.

// Ported to Go from encoder/macroblock.c in x264 core 165, commit b35605ac.

package x264

import "math/bits"

// tallMeanScan has the position of each block of the chroma in the order of the stream for the format 4:2:2.
var tallMeanScan = [8]uint8{0, 2, 1, 5, 3, 6, 4, 7}

// chromaEncoder has the parameters for the chroma of a macroblock in the formats 4:2:0 and 4:2:2.
type chromaEncoder[P sample] struct {
	*coder[P]
	tall      bool // The format is 4:2:2.
	halves    int  // The number of blocks with 8x8 samples in a plane.
	matrix    int
	quantizer int
	means     int // The quantizer for the mean values.
	inter     bool
}

// newChromaEncoder returns the parameters for a macroblock.
//
// Parameters:
//   - inter: the type of the macroblock is inter.
//   - quantizer: the quantizer of the chroma.
func (h *coder[P]) newChromaEncoder(inter bool, quantizer int) chromaEncoder[P] {
	e := chromaEncoder[P]{
		coder: h, tall: h.chromaFormat() == chroma422, halves: 1, matrix: matrixFor(true, !inter), quantizer: quantizer,
		means: quantizer, inter: inter,
	}
	if e.tall {
		e.halves = 2
		e.means += 3
	}
	return e
}

// threshold returns the squared error that is not important.
func (e *chromaEncoder[P]) threshold() int {
	if e.tall {
		return int(lambda2Table[e.quantizer]+16) >> 5
	}
	return int(lambda2Table[e.quantizer]+32) >> 6
}

// transformMeans calculates the coefficients for the mean values of a plane.
//
// Parameters:
//   - d: gets the coefficients.
//   - plane: the plane.
func (e *chromaEncoder[P]) transformMeans(d *[8]int32, plane int) {
	if e.tall {
		transformMeans8x16(d, e.mb.source(plane, 0), e.mb.output(plane, 0))
	} else {
		transformMeans8x8(d, e.mb.source(plane, 0), e.mb.output(plane, 0))
	}
}

// quantizeMeans quantizes the mean values without a search. It tells if a level is not zero.
//
// Parameters:
//   - d: the coefficients.
func (e *chromaEncoder[P]) quantizeMeans(d *[8]int32) bool {
	return quantizeMeans(
		d[:4*e.halves], e.matrices.quant4[e.matrix][e.means][0]>>1, e.matrices.bias4[e.matrix][e.means][0]<<1,
	)
}

// searchMeans quantizes the mean values with the method that the program selected.
//
// Parameters:
//   - d: the coefficients.
//   - plane: the plane.
func (e *chromaEncoder[P]) searchMeans(d *[8]int32, plane int) bool {
	if e.mb.trellis != 0 {
		return e.trellisChromaMeans(d[:4*e.halves], e.means, !e.inter, lumaDC+plane)
	}
	return e.quantizeMeans(d)
}

// storeMeans stores the levels of the mean values in the order of the stream, and converts them to coefficients.
//
// Parameters:
//   - d: the levels.
//   - plane: the plane.
func (e *chromaEncoder[P]) storeMeans(d *[8]int32, plane int) [8]int32 {
	levels := &e.dct.chromaMeans[plane-1]
	factors := &e.matrices.dequant4[e.matrix]
	if e.tall {
		for i, position := range [8]uint8{0, 2, 1, 4, 6, 3, 5, 7} {
			levels[i] = d[position]
		}
		return inverseChromaMeans2x4(d, factors, e.means)
	}
	levels[0], levels[1], levels[2], levels[3] = d[0], d[2], d[1], d[3]
	a, b, c, last := means2x2(d[0], d[1], d[2], d[3])
	factor := factors[e.means%6][0] << (e.means / 6)
	return [8]int32{a * factor >> 5, b * factor >> 5, c * factor >> 5, last * factor >> 5}
}

// addMeans stores the mean values of a plane that has no other levels, and adds them to the prediction. It tells if the plane
// has levels.
//
// Parameters:
//   - d: the levels.
//   - plane: the plane.
func (e *chromaEncoder[P]) addMeans(d *[8]int32, plane int) bool {
	// With a large quantizer, smaller levels always change the samples.
	factor := e.matrices.dequant4[e.matrix][e.means%6][0] << (e.means / 6)
	if factor <= 32*64 && !reduceChromaMeans(d[:4*e.halves], factor) {
		return false
	}
	means := e.storeMeans(d, plane)
	for i := range e.halves {
		addMeans4(e.mb.output(plane, 8*i*outputStride), means[4*i:4*i+4])
	}
	return true
}

// setCount changes the flag for the mean values of a plane.
//
// Parameters:
//   - plane: the plane.
//   - nonzero: the plane has levels.
func (e *chromaEncoder[P]) setCount(plane int, nonzero bool) {
	e.mb.cache.nonzero[cacheIndex[lumaDC+plane]] = uint8(toInt(nonzero))
}

// clearCounts sets the flags of the blocks in a plane to zero.
//
// Parameters:
//   - plane: the plane.
func (e *chromaEncoder[P]) clearCounts(plane int) {
	for i := range e.halves {
		e.mb.cache.setCounts8(16*plane+8*i, 0)
	}
}

// encodeSmooth encodes only the mean values if the error in the chroma is small. It returns false if the error is large.
func (e *chromaEncoder[P]) encodeSmooth() bool {
	threshold := e.threshold()
	var squares [2]int
	if chromaVariance(e.mb.source(1, 0), e.mb.output(1, 0), 8*e.halves, &squares) >= 4*threshold {
		return false
	}
	for plane := 1; plane < 3; plane++ {
		e.setCount(plane, false)
		if squares[plane-1] <= threshold {
			continue
		}
		var d [8]int32
		e.transformMeans(&d, plane)
		if e.searchMeans(&d, plane) && e.addMeans(&d, plane) {
			e.setCount(plane, true)
			e.mb.chromaPattern = 1
		}
	}
	return true
}

// encodePlane encodes a plane. It tells if the plane has levels that are not mean values.
//
// Parameters:
//   - plane: the plane.
//   - decimate: remove levels that are not important.
func (e *chromaEncoder[P]) encodePlane(plane int, decimate bool) bool {
	mb := &e.mb
	var blocks [8]block4
	d := blocks[:4*e.halves]
	for i := range e.halves {
		transformBlocks4(d[4*i:4*i+4], mb.source(plane, 8*i*sourceStride), mb.output(plane, 8*i*outputStride))
	}
	e.denoise4(d, true)
	var means [8]int32
	if e.tall {
		takeMeans2x4(&means, d)
	} else {
		means[0], means[1], means[2], means[3] = means2x2(d[0][0], d[1][0], d[2][0], d[3][0])
		for i := range d {
			d[i][0] = 0
		}
	}

	score, others := 7*toInt(!decimate), false
	for i := range e.halves {
		g := transformGroup{
			matrix: e.matrix, quantizer: e.quantizer, category: catChromaAC, intra: !e.inter, chroma: true,
			first: 16*plane + 8*i, means: true,
		}
		if e.quantizeGroup(d[4*i:], &g, &score, 7) != 0 {
			others = true
		}
	}
	nonzero := e.searchMeans(&means, plane)
	if score < 7 || !others {
		e.clearCounts(plane)
		e.setCount(plane, nonzero && e.addMeans(&means, plane))
		return false
	}
	e.setCount(plane, nonzero)
	if nonzero {
		coefficients := e.storeMeans(&means, plane)
		for i := range d {
			d[i][0] = coefficients[i]
		}
	}
	for i := range e.halves {
		addInverseBlocks4(mb.output(plane, 8*i*outputStride), d[4*i:4*i+4])
	}
	return true
}

// keepPlane stores a plane without loss of information. It tells if the plane has levels that are not mean values.
//
// Parameters:
//   - plane: the plane.
func (e *chromaEncoder[P]) keepPlane(plane int) (others bool) {
	means := &e.dct.chromaMeans[plane-1]
	all := int32(0)
	for i := range 4 * e.halves {
		x, y := i&1, i>>1
		index, position := 16*plane+i+i&4, i
		if e.tall {
			position = int(tallMeanScan[i])
		}
		first, nonzero := e.keepMeanBlock(plane, index, 4*x+4*y*sourceStride, 4*x+4*y*outputStride)
		means[position] = first
		all |= first
		others = others || nonzero
	}
	e.setCount(plane, all != 0)
	return others
}

// encodeChroma encodes the chroma of a macroblock in the formats 4:2:0 and 4:2:2.
//
// Parameters:
//   - inter: the type of the macroblock is inter.
//   - quantizer: the quantizer of the chroma.
func (h *coder[P]) encodeChroma(inter bool, quantizer int) {
	mb := &h.mb
	e := h.newChromaEncoder(inter, quantizer)
	decimate := inter && mb.decimate
	mb.chromaPattern = 0
	if mb.reduceNoise {
		h.noiseCount[2] += 4
	}
	e.clearCounts(1)
	e.clearCounts(2)
	limit := 18
	if mb.trellis != 0 {
		limit = 12
	}
	if decimate && quantizer >= limit && !mb.reduceNoise && e.encodeSmooth() {
		return
	}
	others := false
	for plane := 1; plane < 3; plane++ {
		if mb.lossless {
			others = e.keepPlane(plane) || others
		} else {
			others = e.encodePlane(plane, decimate) || others
		}
	}
	switch {
	case others:
		mb.chromaPattern = 2
	case mb.cache.nonzero[cacheIndex[chromaDC]]|mb.cache.nonzero[cacheIndex[chromaDC+1]] != 0:
		mb.chromaPattern = 1
	}
}

// canSkip tells if the macroblock has no important levels after the prediction of a skipped macroblock. If the slice is a B
// slice, the output must have the prediction.
//
// Parameters:
//   - bidirectional: the slice is a B slice.
func (h *coder[P]) canSkip(bidirectional bool) bool {
	mb := &h.mb
	x, y := 0, 0
	if !bidirectional {
		x = min(max(int(mb.cache.skipVector[0]), mb.vectorMin[0]), mb.vectorMax[0])
		y = min(max(int(mb.cache.skipVector[1]), mb.vectorMin[1]), mb.vectorMax[1])
	}
	for plane := range h.lumaPlanes() {
		if !bidirectional {
			h.k.moveLuma(
				mb.output(plane, 0), outputStride, &mb.pic.references[0][0][plane], x, y, 16, 16, &h.header.weights[0][plane],
			)
		}
		if !h.canSkipLuma(plane) {
			return false
		}
	}
	if h.hasSmallChroma() {
		e := h.newChromaEncoder(true, mb.chromaQuantizer)
		if !bidirectional {
			h.moveChroma(mb.output(1, 0), mb.output(2, 0), outputStride, &mb.pic.references[0][0][1], 0, x, y, 8, 8*e.halves)
		}
		for plane := 1; plane < 3; plane++ {
			if w := &h.header.weights[0][plane]; !bidirectional && w.active {
				h.k.weigh(mb.output(plane, 0), outputStride, mb.output(plane, 0), outputStride, w, 8, 8*e.halves)
			}
			if !e.canSkip(plane) {
				return false
			}
		}
	}
	mb.skipMotion = true
	return true
}

// scoreBlocks quantizes four blocks and adds the scores of [decimateScore]. It returns false if the score is not smaller than
// the limit.
//
// Parameters:
//   - d: the coefficients of the blocks.
//   - matrix, quantizer: the parameters for the quantization.
//   - first: the first level for the score.
//   - score: the score.
//   - limit: the limit.
func (h *coder[P]) scoreBlocks(d []block4, matrix, quantizer, first int, score *int, limit int) bool {
	mask := quantizeBlocks(d[:4], &h.matrices.quant4[matrix][quantizer], &h.matrices.bias4[matrix][quantizer])
	for ; mask != 0; mask &= mask - 1 {
		var levels block4
		scanBlock(levels[:], d[bits.TrailingZeros(mask)][:], scan4[toInt(h.mb.interlaced)][:])
		*score += decimateScore(levels[first:])
		if *score >= limit {
			return false
		}
	}
	return true
}

// canSkipLuma tells if a plane has no important levels.
//
// Parameters:
//   - plane: the plane.
func (h *coder[P]) canSkipLuma(plane int) bool {
	score := 0
	for i := range 4 {
		var d [4]block4
		transformBlocks4(d[:], h.mb.source(plane, sourceOffset[4*i]), h.mb.output(plane, outputOffset[4*i]))
		h.denoise4(d[:], plane > 0)
		if !h.scoreBlocks(d[:], matrixFor(plane > 0, false), h.quantizerOf(plane), 0, &score, 6) {
			return false
		}
	}
	return true
}

// canSkip tells if a plane of the chroma has no important levels.
//
// Parameters:
//   - plane: the plane.
func (e *chromaEncoder[P]) canSkip(plane int) bool {
	mb := &e.mb
	threshold := e.threshold()
	size := pick(e.tall, size8x16, size8x8)
	squares := e.k.ssd[size](mb.output(plane, 0), outputStride, mb.source(plane, 0), sourceStride)
	if squares < threshold {
		return true
	}

	var blocks [8]block4
	d := blocks[:4*e.halves]
	transform := func() {
		for i := range e.halves {
			transformBlocks4(d[4*i:4*i+4], mb.source(plane, 8*i*sourceStride), mb.output(plane, 8*i*outputStride))
		}
	}
	var means [8]int32
	if mb.reduceNoise {
		transform()
		e.denoise4(d, true)
		for i := range d {
			means[i], d[i][0] = d[i][0], 0
		}
	} else {
		e.transformMeans(&means, plane)
	}
	if e.quantizeMeans(&means) {
		return false
	}
	if squares < 4*threshold {
		return true
	}
	if !mb.reduceNoise {
		transform()
		for i := range d {
			d[i][0] = 0
		}
	}
	score := 0
	for i := range e.halves {
		if !e.scoreBlocks(d[4*i:], e.matrix, e.quantizer, 1, &score, 7) {
			return false
		}
	}
	return true
}
