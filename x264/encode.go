// The encoder for macroblocks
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

// Ported to Go from encoder/macroblock.c and encoder/macroblock.h in x264 core 165, commit b35605ac.

package x264

import "math/bits"

// transformGroup has the parameters for the quantization of four blocks of 4x4 pixels.
type transformGroup struct {
	matrix    int // The number of the matrix.
	quantizer int
	category  int
	intra     bool
	chroma    bool // The blocks are in a chroma plane.
	first     int  // The index of the first block in the coefficients.
	search    int  // The index of the first block for the trellis search.
	step      int  // The difference between the indexes for the trellis search.
	means     bool // A different transform has the mean values. The blocks have only 15 levels.
}

// setCounts8 changes the flags of a block of 8x8 pixels.
//
// Parameters:
//   - index: the first block of 4x4 pixels.
//   - value: 1 if the block has levels, or 0.
func (c *cache) setCounts8(index int, value uint8) {
	at := cacheIndex[index]
	c.nonzero[at], c.nonzero[at+1], c.nonzero[at+8], c.nonzero[at+9] = value, value, value, value
}

// clearCounts sets the flags of a plane to zero.
//
// Parameters:
//   - plane: the plane.
func (c *cache) clearCounts(plane int) {
	for i := range 4 {
		c.setCounts8(16*plane+4*i, 0)
	}
}

// matrixFor returns the number of the matrix for a macroblock.
//
// Parameters:
//   - chroma: the block uses the matrix for the chroma.
//   - intra: the type of the macroblock is intra.
func matrixFor(chroma, intra bool) int { return 2*toInt(chroma) + toInt(!intra) }

// quantizerOf returns the quantizer for a plane.
//
// Parameters:
//   - plane: the plane.
func (h *coder[P]) quantizerOf(plane int) int {
	if plane == 0 {
		return h.mb.quantizer
	}
	return h.mb.chromaQuantizer
}

// denoise4 removes noise from blocks of 4x4 pixels, if the program selected this.
//
// Parameters:
//   - d: the coefficients of the blocks.
//   - chroma: the blocks are in a chroma plane.
func (h *coder[P]) denoise4(d []block4, chroma bool) {
	if h.mb.reduceNoise {
		kind := 2 * toInt(chroma)
		for i := range d {
			denoise(d[i][:], h.noiseSums[kind][:], h.noiseOffsets[kind][:])
		}
	}
}

// quantizeBlock4 quantizes a block of 4x4 pixels. It tells if the block has levels.
//
// Parameters:
//   - d: the coefficients.
//   - g: the parameters.
//   - i: the index of the block in the group.
func (h *coder[P]) quantizeBlock4(d *block4, g *transformGroup, i int) bool {
	if h.mb.trellis != 0 {
		return h.trellis4(d, g.matrix, g.quantizer, g.category, g.intra, g.chroma, g.search+i*g.step)
	}
	return quantize(d[:], h.matrices.quant4[g.matrix][g.quantizer][:], h.matrices.bias4[g.matrix][g.quantizer][:])
}

// quantizeGroup quantizes four blocks of 4x4 pixels, stores their levels and calculates the coefficients that the decoder has.
// It returns a bit for each block with levels.
//
// Parameters:
//   - d: the coefficients of the four blocks.
//   - g: the parameters.
//   - score: the function adds the scores of [decimateScore].
//   - limit: the function adds no more scores if the sum is not smaller than this.
func (h *coder[P]) quantizeGroup(d []block4, g *transformGroup, score *int, limit int) (mask uint) {
	if h.mb.trellis != 0 {
		for i := range d[:4] {
			if h.quantizeBlock4(&d[i], g, i) {
				mask |= 1 << i
				h.mb.cache.nonzero[cacheIndex[g.first+i]] = 1 // The search for the next block uses this flag.
			}
		}
	} else {
		mask = quantizeBlocks(d[:4], &h.matrices.quant4[g.matrix][g.quantizer], &h.matrices.bias4[g.matrix][g.quantizer])
	}
	for rest := mask; rest != 0; rest &= rest - 1 {
		i := bits.TrailingZeros(rest)
		levels := h.restoreBlock4(&d[i], g, g.first+i)
		if *score < limit {
			*score += decimateScore(levels[toInt(g.means):])
		}
	}
	return mask
}

// restoreBlock4 stores the levels of a block of 4x4 pixels and calculates the coefficients that the decoder has.
//
// Parameters:
//   - d: the levels. They change to the coefficients.
//   - g: the parameters.
//   - index: the index of the block.
func (h *coder[P]) restoreBlock4(d *block4, g *transformGroup, index int) *block4 {
	levels := &h.dct.small[index]
	scanBlock(levels[:], d[:], scan4[toInt(h.mb.interlaced)][:])
	dequantize4(d, &h.matrices.dequant4[g.matrix], g.quantizer)
	h.mb.cache.nonzero[cacheIndex[index]] = 1
	return levels
}

// quantizeBlock8 quantizes a block of 8x8 pixels and stores its levels. It tells if the block has levels.
//
// Parameters:
//   - d: the coefficients.
//   - plane: the plane.
//   - index: the index of the block, from 0 to 3.
//   - intra: the type of the macroblock is intra.
func (h *coder[P]) quantizeBlock8(d *block8, plane, index int, intra bool) bool {
	matrix, quantizer := matrixFor(plane > 0, intra), h.quantizerOf(plane)
	if h.mb.reduceNoise {
		kind := 1 + 2*toInt(plane > 0)
		denoise(d[:], h.noiseSums[kind][:], h.noiseOffsets[kind][:])
	}
	var nonzero bool
	if h.mb.trellis != 0 {
		nonzero = h.trellis8(d, matrix, quantizer, planeCategory[catLuma8x8][plane], intra, plane > 0, 4*plane+index)
	} else {
		nonzero = quantize(d[:], h.matrices.quant8[matrix][quantizer][:], h.matrices.bias8[matrix][quantizer][:])
	}
	if nonzero {
		scanBlock(h.dct.large[4*plane+index][:], d[:], scan8[toInt(h.mb.interlaced)][:])
	}
	return nonzero
}

// restoreBlock8 adds the result of the inverse transform of a block of 8x8 pixels to the prediction.
//
// Parameters:
//   - d: the levels.
//   - plane, index, intra: refer to [coder.quantizeBlock8].
func (h *coder[P]) restoreBlock8(d *block8, plane, index int, intra bool) {
	dequantize8(d, &h.matrices.dequant8[matrixFor(plane > 0, intra)], h.quantizerOf(plane))
	addInverse8(h.mb.output(plane, outputOffset[4*index]), d)
	h.mb.cache.setCounts8(16*plane+4*index, 1)
	h.mb.lumaPattern |= 1 << index
}

// keepBlock4 stores a block of 4x4 pixels without loss of information. It tells if the block has levels.
//
// Parameters:
//   - plane: the plane.
//   - index: the index of the block, from 0 to 15.
func (h *coder[P]) keepBlock4(plane, index int) bool {
	at := 16*plane + index
	first, others := subtractBlock(
		h.dct.small[at][:], h.mb.source(plane, sourceOffset[index]), h.mb.output(plane, outputOffset[index]),
		scan4[toInt(h.mb.interlaced)][:], 4,
	)
	nonzero := toInt(first != 0 || others)
	h.mb.cache.nonzero[cacheIndex[at]] = uint8(nonzero)
	return nonzero != 0
}

// keepMeanBlock stores a block of 4x4 pixels without loss of information. The function stores the first difference separately.
// It returns this difference, and tells if the block has other levels.
//
// Parameters:
//   - plane: the plane.
//   - index: the index of the block in the coefficients.
//   - source, output: the positions of the block in the copies of the macroblock.
func (h *coder[P]) keepMeanBlock(plane, index, source, output int) (first int32, nonzero bool) {
	levels := &h.dct.small[index]
	first, nonzero = subtractBlock(
		levels[:], h.mb.source(plane, source), h.mb.output(plane, output), scan4[toInt(h.mb.interlaced)][:], 4,
	)
	levels[0] = 0
	h.mb.cache.nonzero[cacheIndex[index]] = uint8(toInt(nonzero))
	return first, nonzero
}

// keepBlock8 stores a block of 8x8 pixels without loss of information. It tells if the block has levels.
//
// Parameters:
//   - plane: the plane.
//   - index: the index of the block, from 0 to 3.
func (h *coder[P]) keepBlock8(plane, index int) bool {
	first, others := subtractBlock(
		h.dct.large[4*plane+index][:], h.mb.source(plane, sourceOffset[4*index]), h.mb.output(plane, outputOffset[4*index]),
		scan8[toInt(h.mb.interlaced)][:], 8,
	)
	nonzero := toInt(first != 0 || others)
	h.mb.cache.setCounts8(16*plane+4*index, uint8(nonzero))
	return nonzero != 0
}

// encodeIntra4 encodes an intra block of 4x4 pixels.
//
// Parameters:
//   - plane: the plane.
//   - index: the index of the block, from 0 to 15.
//   - mode: the mode.
//   - predict: write the prediction. If it is false, the output already has the prediction.
func (h *coder[P]) encodeIntra4(plane, index int, mode int8, predict bool) {
	mb := &h.mb
	output := mb.output(plane, outputOffset[index])
	if predict {
		if mb.lossless {
			h.predictLossless4(plane, index, int(mode))
		} else {
			h.predict4[mode](mb.around(plane, outputOffset[index]))
		}
	}
	if mb.lossless {
		mb.lumaPattern |= toInt(h.keepBlock4(plane, index)) << (index >> 2)
		return
	}
	at := 16*plane + index
	g := transformGroup{
		matrix: matrixFor(plane > 0, true), quantizer: h.quantizerOf(plane), category: planeCategory[catLuma4x4][plane],
		intra: true, chroma: plane > 0, search: at,
	}
	if h.encodeBlock4(mb.source(plane, sourceOffset[index]), output, &g, at) {
		mb.lumaPattern |= 1 << (index >> 2)
	}
}

// encodeBlock4 transforms a block of 4x4 pixels and adds the result of the inverse transform to the prediction. It tells if the
// block has levels.
//
// Parameters:
//   - source, output: the blocks in the copies of the macroblock.
//   - g: the parameters.
//   - index: the index of the block.
func (h *coder[P]) encodeBlock4(source, output []P, g *transformGroup, index int) bool {
	var d [1]block4
	transform4(&d[0], source, output)
	h.denoise4(d[:], g.chroma)
	if g.means {
		d[0][0] = 0
	}
	if !h.quantizeBlock4(&d[0], g, 0) {
		h.mb.cache.nonzero[cacheIndex[index]] = 0
		return false
	}
	h.restoreBlock4(&d[0], g, index)
	addInverse4(output, &d[0])
	return true
}

// encodeIntra8 encodes an intra block of 8x8 pixels.
//
// Parameters:
//   - plane: the plane.
//   - index: the index of the block, from 0 to 3.
//   - mode: the mode.
//   - edges: the filtered neighbors, or nil if the function must calculate them.
//   - predict: write the prediction. If it is false, the output already has the prediction.
func (h *coder[P]) encodeIntra8(plane, index int, mode int8, edges *edges8[P], predict bool) {
	mb := &h.mb
	offset := outputOffset[4*index]
	output := mb.output(plane, offset)
	if predict {
		var buffer edges8[P]
		if edges == nil {
			edges = &buffer
			filterEdges(mb.around(plane, offset), edges, mb.neighbors8[index], neighborsFor[mode])
		}
		if mb.lossless {
			h.predictLossless8(plane, index, int(mode), edges)
		} else {
			predict8x8(output, edges, int(mode))
		}
	}
	if mb.lossless {
		mb.lumaPattern |= toInt(h.keepBlock8(plane, index)) << index
		return
	}
	var d block8
	transform8(&d, mb.source(plane, sourceOffset[4*index]), output)
	if h.quantizeBlock8(&d, plane, index, true) {
		h.restoreBlock8(&d, plane, index, true)
	} else {
		mb.cache.setCounts8(16*plane+4*index, 0)
	}
}

// encodeIntra16 encodes a plane of an intra macroblock with one mode.
//
// Parameters:
//   - plane: the plane.
func (h *coder[P]) encodeIntra16(plane int) {
	mb := &h.mb
	source, output := mb.source(plane, 0), mb.output(plane, 0)
	count := &mb.cache.nonzero[cacheIndex[lumaDC+plane]]
	scan := scan4[toInt(mb.interlaced)][:]
	var means block4
	if mb.lossless {
		h.predictLossless16(plane, mb.mode16)
		for i := range 16 {
			first, nonzero := h.keepMeanBlock(plane, 16*plane+i, sourceOffset[i], outputOffset[i])
			means[blockByColumn[i]] = first
			if nonzero {
				mb.lumaPattern = 15
			}
		}
		*count = uint8(toInt(means != block4{}))
		scanBlock(h.dct.means16[plane][:], means[:], scan)
		return
	}
	h.predict16[mb.mode16](mb.around(plane, 0))

	mb.cache.clearCounts(plane)
	var d [16]block4
	transformBlocks4(d[:], source, output)
	h.denoise4(d[:], false)
	for i := range d {
		means[blockByRow[i]], d[i][0] = d[i][0], 0
	}
	quantizer := h.quantizerOf(plane)
	g := transformGroup{
		matrix: matrixFor(plane > 0, true), quantizer: quantizer, category: planeCategory[catLumaAC][plane],
		intra: true, chroma: plane > 0, step: 1, means: true,
	}
	score, others := 0, false
	if !mb.decimate {
		score = 9
	}
	for i := 0; i < 16; i += 4 {
		g.first, g.search = 16*plane+i, i
		if h.quantizeGroup(d[i:], &g, &score, 6) != 0 {
			others = true
		}
	}
	// The flags of the 16 blocks use many bits, thus the encoder removes levels that are not important.
	if score < 6 {
		mb.cache.clearCounts(plane)
		others = false
	} else if others {
		mb.lumaPattern = 15
	}

	transformMeans4x4(&means)
	var nonzero bool
	if mb.trellis != 0 {
		nonzero = h.trellisMeans16(&means, g.matrix, quantizer, planeCategory[catLumaDC][plane], lumaDC+plane)
	} else {
		nonzero = quantizeMeans(means[:], h.matrices.quant4[g.matrix][quantizer][0]>>1, h.matrices.bias4[g.matrix][quantizer][0]<<1)
	}
	*count = uint8(toInt(nonzero))
	if nonzero {
		scanBlock(h.dct.means16[plane][:], means[:], scan)
		hadamardMeans(&means)
		dequantizeMeans(&means, &h.matrices.dequant4[g.matrix], quantizer)
		for i := range d {
			d[i][0] = means[blockByRow[i]]
		}
	}
	if others {
		addInverseBlocks4(output, d[:])
	} else if nonzero {
		addMeans4(output, means[:])
	}
}

// encodeSkipped stores that the macroblock has no levels.
func (h *coder[P]) encodeSkipped() {
	mb := &h.mb
	for plane := range 3 {
		mb.cache.clearCounts(plane)
	}
	mb.lumaPattern, mb.chromaPattern = 0, 0
	mb.patterns[mb.at] = 0
}

// encodeInter encodes the luma of an inter macroblock.
func (h *coder[P]) encodeInter() {
	mb := &h.mb
	score := 0
	decimate := mb.decimate
	if mb.largeTransform && mb.trellis != 0 && h.param.CABAC {
		decimate = false // The trellis search already removes these levels.
	}
	for plane := range h.lumaPlanes() {
		if mb.lossless {
			for i := range 4 {
				mb.lumaPattern |= toInt(h.keepInter8(plane, i)) << i
			}
			continue
		}
		mb.cache.clearCounts(plane)
		if mb.largeTransform {
			h.encodeInterLarge(plane, decimate, &score)
		} else {
			h.encodeInterSmall(plane, decimate, &score)
		}
	}
}

// keepInter8 stores a block of 8x8 pixels of an inter macroblock without loss of information. It tells if the block has levels.
//
// Parameters:
//   - plane: the plane.
//   - index: the index of the block, from 0 to 3.
func (h *coder[P]) keepInter8(plane, index int) (nonzero bool) {
	if h.mb.largeTransform {
		return h.keepBlock8(plane, index)
	}
	for i := 4 * index; i < 4*index+4; i++ {
		if h.keepBlock4(plane, i) {
			nonzero = true
		}
	}
	return nonzero
}

// encodeInterLarge encodes a plane of an inter macroblock with the 8x8 transform.
//
// Parameters:
//   - plane: the plane.
//   - decimate: remove levels that are not important.
//   - score: the sum of the scores of all planes.
func (h *coder[P]) encodeInterLarge(plane int, decimate bool, score *int) {
	mb := &h.mb
	var d [4]block8
	for i := range d {
		transform8(&d[i], mb.source(plane, sourceOffset[4*i]), mb.output(plane, outputOffset[4*i]))
	}
	if mb.reduceNoise {
		h.noiseCount[1+2*toInt(plane > 0)] += 4
	}
	pattern := uint(0)
	for i := range d {
		if !h.quantizeBlock8(&d[i], plane, i, false) {
			continue
		}
		if decimate {
			s := decimateScore(h.dct.large[4*plane+i][:])
			*score += s
			if s < 4 {
				continue
			}
		}
		pattern |= 1 << i
	}
	if *score < 6 && decimate {
		return
	}
	for ; pattern != 0; pattern &= pattern - 1 {
		i := bits.TrailingZeros(pattern)
		h.restoreBlock8(&d[i], plane, i, false)
	}
}

// interGroup returns the parameters for four blocks of 4x4 pixels in an inter macroblock.
//
// Parameters:
//   - plane: the plane.
//   - first: the first block, from 0 to 15.
func (h *coder[P]) interGroup(plane, first int) transformGroup {
	return transformGroup{
		matrix: matrixFor(plane > 0, false), quantizer: h.quantizerOf(plane), category: planeCategory[catLuma4x4][plane],
		chroma: plane > 0, first: 16*plane + first, search: 16*plane + first, step: 1,
	}
}

// encodeInterSmall encodes a plane of an inter macroblock with the 4x4 transform.
//
// Parameters: refer to [coder.encodeInterLarge].
func (h *coder[P]) encodeInterSmall(plane int, decimate bool, score *int) {
	mb := &h.mb
	var d [16]block4
	transformBlocks4(d[:], mb.source(plane, 0), mb.output(plane, 0))
	if mb.reduceNoise {
		h.noiseCount[2*toInt(plane > 0)] += 16
		h.denoise4(d[:], plane > 0)
	}
	pattern := uint(0)
	for i := range 4 {
		g := h.interGroup(plane, 4*i)
		s := 6 * toInt(!decimate)
		if h.quantizeGroup(d[4*i:], &g, &s, 6) == 0 {
			continue
		}
		*score += s
		if s < 4 {
			mb.cache.setCounts8(16*plane+4*i, 0)
		} else {
			pattern |= 1 << i
		}
	}
	if *score < 6 {
		mb.cache.clearCounts(plane)
		return
	}
	mb.lumaPattern |= int(pattern)
	for ; pattern != 0; pattern &= pattern - 1 {
		i := bits.TrailingZeros(pattern)
		addInverseBlocks4(mb.output(plane, outputOffset[4*i]), d[4*i:4*i+4])
	}
}

// copySourceBlock copies the source of the macroblock to the output.
func (h *coder[P]) copySourceBlock() {
	mb := &h.mb
	for plane := range h.lumaPlanes() {
		h.k.copy(mb.output(plane, 0), outputStride, mb.source(plane, 0), sourceStride, 16, 16)
	}
	if h.hasSmallChroma() {
		for plane := 1; plane < 3; plane++ {
			h.k.copy(mb.output(plane, 0), outputStride, mb.source(plane, 0), sourceStride, 8, 16>>h.chromaShiftY)
		}
	}
}

// restoreIntra gets the results that the mode decision kept for an intra macroblock.
//
// Parameters:
//   - samples: the decoded samples.
//   - counts: the flags of the blocks.
//   - pattern: the pattern of the luma.
func (h *coder[P]) restoreIntra(samples []P, counts *[4][4]uint8, pattern int) {
	h.k.copy(h.mb.output(0, 0), outputStride, samples, 16, 16, 16)
	for y := range counts {
		copy(h.mb.cache.nonzero[cacheStart+8*y:], counts[y][:])
	}
	h.mb.lumaPattern = pattern
}

// encodeMacroblock transforms and quantizes the macroblock, and calculates the decoded samples. If a macroblock has no levels
// and the prediction permits this, the type changes to a skipped macroblock.
func (h *coder[P]) encodeMacroblock() {
	mb := &h.mb
	mb.lumaPattern = 0
	for plane := range h.lumaPlanes() {
		mb.cache.nonzero[cacheIndex[lumaDC+plane]] = 0
	}
	if mb.kind == typeIPCM {
		h.copySourceBlock()
		return
	}
	keepType := !mb.allowSkip
	if keepType {
		switch mb.kind {
		case typePSkip:
			mb.kind = typePL0
		case typeBSkip:
			mb.kind = typeBDirect
		}
	}

	intra := mb.kind.intra()
	if !intra && !mb.skipMotion {
		if mb.kind == typePSkip {
			h.predictOne(0, 0, 0, 4, 4)
		} else {
			h.predictMotion()
		}
	}
	switch mb.kind {
	case typePSkip, typeBSkip:
		h.encodeSkipped()
		return
	case typeI16x16:
		mb.largeTransform = false
		for plane := range h.lumaPlanes() {
			h.encodeIntra16(plane)
		}
	case typeI8x8:
		mb.largeTransform = true
		first := 0
		if mb.skipIntra != 0 {
			// The mode decision already encoded three of the four blocks.
			h.restoreIntra(mb.pic.backup8[:], &mb.pic.backupNonzero8, mb.pic.backupPattern8)
			if mb.skipIntra == 2 {
				copy(h.dct.large[:], mb.pic.backupLarge[:])
			}
			first = 3
		}
		for plane := range h.lumaPlanes() {
			for i := first; i < 4; i++ {
				h.encodeIntra8(plane, i, mb.cache.modes[cacheIndex[4*i]], nil, true)
			}
			first = 0
		}
	case typeI4x4:
		mb.largeTransform = false
		first := 0
		if mb.skipIntra != 0 {
			h.restoreIntra(mb.pic.backup4[:], &mb.pic.backupNonzero4, mb.pic.backupPattern4)
			if mb.skipIntra == 2 {
				copy(h.dct.small[:], mb.pic.backupSmall[:])
			}
			first = 15
		}
		for plane := range h.lumaPlanes() {
			for i := first; i < 16; i++ {
				h.extendTopRight(plane, i)
				h.encodeIntra4(plane, i, mb.cache.modes[cacheIndex[i]], true)
			}
			first = 0
		}
	default:
		h.encodeInter()
	}

	mb.chromaPattern = 0
	if h.hasSmallChroma() {
		if intra {
			h.predictIntraChroma()
		}
		h.encodeChroma(!intra, mb.chromaQuantizer)
	}
	h.storePattern()
	if !keepType && mb.lumaPattern|mb.chromaPattern == 0 {
		switch {
		case mb.kind == typePL0 && mb.partition == part16x16 && mb.cache.reference[0][cacheStart] == 0 &&
			mb.cache.vectors[0][cacheStart] == mb.cache.skipVector:
			mb.kind = typePSkip
		case mb.kind == typeBDirect:
			mb.kind = typeBSkip
		}
	}
}

// storePattern stores the pattern of the macroblock for the next macroblocks.
func (h *coder[P]) storePattern() {
	mb := &h.mb
	pattern := mb.chromaPattern<<4 | mb.lumaPattern
	if h.param.CABAC {
		for i := range 3 {
			pattern |= int(mb.cache.nonzero[cacheIndex[lumaDC+i]]) << (8 + i)
		}
	}
	mb.patterns[mb.at] = int16(pattern)
}

// extendTopRight writes the samples at the top right of a block of 4x4 pixels if they are not available.
//
// Parameters:
//   - plane: the plane.
//   - index: the index of the block.
func (h *coder[P]) extendTopRight(plane, index int) {
	if h.mb.neighbors4[index]&(hasTopRight|hasTop) == hasTop {
		row := h.mb.around(plane, outputOffset[index])
		fill(row[5:], 4, 1, row[4])
	}
}

// predictIntraChroma writes the prediction of the chroma for the mode of the macroblock.
func (h *coder[P]) predictIntraChroma() {
	mb := &h.mb
	for plane := 1; plane < 3; plane++ {
		if mb.lossless {
			h.predictLosslessChroma(plane, mb.chromaMode)
		} else {
			h.predictChroma[mb.chromaMode](mb.around(plane, 0))
		}
	}
}

// encodeInter8 encodes a block of 8x8 pixels of an inter macroblock for the mode decision. It does not encode the mean values
// of the chroma.
//
// Parameters:
//   - index: the index of the block, from 0 to 3.
func (h *coder[P]) encodeInter8(index int) {
	mb := &h.mb
	mb.chromaPattern = 0
	mb.lumaPattern &^= 1 << index
	if !mb.skipMotion {
		h.predictMotion8(index)
	}
	for plane := range h.lumaPlanes() {
		source, output := mb.source(plane, sourceOffset[4*index]), mb.output(plane, outputOffset[4*index])
		switch {
		case mb.lossless:
			mb.lumaPattern |= toInt(h.keepInter8(plane, index)) << index
		case mb.largeTransform:
			var d block8
			transform8(&d, source, output)
			mb.cache.setCounts8(16*plane+4*index, 0)
			if h.quantizeBlock8(&d, plane, index, false) &&
				(!mb.decimate || mb.trellis != 0 || decimateScore(h.dct.large[4*plane+index][:]) >= 4) {
				h.restoreBlock8(&d, plane, index, false)
			}
		default:
			var d [4]block4
			transformBlocks4(d[:], source, output)
			mb.cache.setCounts8(16*plane+4*index, 0)
			h.denoise4(d[:], plane > 0)
			g := h.interGroup(plane, 4*index)
			score := 4 * toInt(!mb.decimate)
			if h.quantizeGroup(d[:], &g, &score, 4) == 0 {
				continue
			}
			if score < 4 {
				mb.cache.setCounts8(16*plane+4*index, 0)
			} else {
				addInverseBlocks4(output, d[:])
				mb.lumaPattern |= 1 << index
			}
		}
	}
	if h.hasSmallChroma() {
		h.encodeInterChroma8(index)
		mb.chromaPattern = 2
	}
}

// encodeInterChroma8 encodes the chroma of a block of 8x8 pixels without the mean values.
//
// Parameters:
//   - index: the index of the block, from 0 to 3.
func (h *coder[P]) encodeInterChroma8(index int) {
	mb := &h.mb
	x, y := index&1, index>>1
	tall := h.chromaFormat() == chroma422
	g := transformGroup{
		matrix: matrixInterC, quantizer: mb.chromaQuantizer, category: catChromaAC, chroma: true, means: true,
	}
	for plane := 1; plane < 3; plane++ {
		first := 16*plane + index
		if tall {
			first = 16*plane + 8*y + x
		}
		for i := range 1 + toInt(tall) {
			row := 4*y<<toInt(tall) + 4*i
			source, output, at := row*sourceStride+4*x, row*outputStride+4*x, first+2*i
			if mb.lossless {
				h.keepMeanBlock(plane, at, source, output)
			} else {
				h.encodeBlock4(mb.source(plane, source), mb.output(plane, output), &g, at)
			}
		}
	}
}

// encodeInter4 encodes a block of 4x4 pixels of an inter macroblock for the mode decision. It encodes only the planes with the
// size of the luma. The output must have the prediction.
//
// Parameters:
//   - index: the index of the block, from 0 to 15.
func (h *coder[P]) encodeInter4(index int) {
	mb := &h.mb
	for plane := range h.lumaPlanes() {
		if mb.lossless {
			h.keepBlock4(plane, index)
			continue
		}
		g := h.interGroup(plane, index)
		h.encodeBlock4(mb.source(plane, sourceOffset[index]), mb.output(plane, outputOffset[index]), &g, 16*plane+index)
	}
}

// updateNoise calculates the offsets of the noise reduction from the statistics.
func (h *coder[P]) updateNoise() {
	h.noiseOffsets, h.noiseSums, h.noiseCount = &h.denoiseOffsets, &h.noiseSumBuffer[0], &h.noiseCounts[0]
	for kind := range 3 + toInt(h.chromaFormat() == chroma444) {
		weights, limit := squaredWeights4[:], uint32(1<<18)
		if kind&1 != 0 {
			weights, limit = squaredWeights8[:], 1<<16
		}
		sums, offsets := &h.noiseSums[kind], &h.noiseOffsets[kind]
		if h.noiseCount[kind] > limit {
			for i := range weights {
				sums[i] >>= 1
			}
			h.noiseCount[kind] >>= 1
		}
		for i, w := range weights {
			sum := uint64(sums[i])
			offsets[i] = uint32((uint64(h.param.Analysis.NoiseReduction)*uint64(h.noiseCount[kind]) + sum/2) / (sum*uint64(w)/256 + 1))
		}
		offsets[0] = 0 // The mean values have no noise.
	}
}
