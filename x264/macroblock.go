// The data of the macroblocks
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

// Ported to Go from common/macroblock.c and common/macroblock.h in x264 core 165, commit b35605ac.

package x264

// leftTable has the positions of the blocks at the left side in the data of the neighbors.
type leftTable struct {
	intra         [4]uint8
	nonzero       [4]uint8
	nonzeroChroma [4]uint8
	vectors       [4]int
	references    [4]int
}

// leftTables has the tables for the four arrangements of field macroblocks and frame macroblocks.
var leftTables = [4]leftTable{
	// The current macroblock is progressive.
	{[4]uint8{4, 4, 5, 5}, [4]uint8{3, 3, 7, 7}, [4]uint8{17, 17, 33, 33}, [4]int{0, 0, 1, 1}, [4]int{}},
	{[4]uint8{6, 6, 3, 3}, [4]uint8{11, 11, 15, 15}, [4]uint8{21, 21, 37, 37}, [4]int{2, 2, 3, 3}, [4]int{1, 1, 1, 1}},
	// The current macroblock has fields.
	{[4]uint8{4, 6, 4, 6}, [4]uint8{3, 11, 3, 11}, [4]uint8{17, 17, 33, 33}, [4]int{0, 2, 0, 2}, [4]int{0, 1, 0, 1}},
	// Both macroblocks are the same.
	{[4]uint8{4, 5, 6, 3}, [4]uint8{3, 7, 11, 15}, [4]uint8{17, 21, 33, 37}, [4]int{0, 1, 2, 3}, [4]int{0, 0, 1, 1}},
}

// position has the fields of a macroblock that a thread gets from the thread before.
type position struct {
	width, height, count int
	stride               int // The distance between two rows in the tables with one entry for each macroblock.
	stride8, stride4     int // The same for tables with entries for blocks of 8x8 and 4x4 pixels.
	left8, left4         [2]int
	x, y, at, at8, at4   int

	motion         MotionMethod
	subpixel       int
	chromaMotion   bool
	trellis        int
	reduceNoise    bool
	decimate       bool
	psyRD          int
	psyTrellis     int
	interlaced     bool
	adaptiveFields bool

	// The limits for the vectors, in quarters of a pixel. The arrays for the rows have the limits for the two progressive
	// macroblocks of a pair and for field macroblocks.
	vectorMin, vectorMax       [2]int
	rowMin, rowMax             [3]int
	searchMin, searchMax       [2]int // The limits for the search. They also obey the limit of the level.
	searchRowMin, searchRowMax [3]int
	wholeMin, wholeMax         [2]int // The limits for the search, in pixels.
	wholeRowMin, wholeRowMax   [3]int

	neighbors       uint
	neighbors8      [4]uint
	neighbors4      [16]uint
	neighborsIntra  uint // The neighbors that intra macroblocks can use.
	neighborsFrame  uint // The neighbors in all slices.
	typeTop         macroblockType
	typeLeft        [2]macroblockType
	typeTopLeft     macroblockType
	typeTopRight    macroblockType
	previous        int
	left            [2]int
	top             int
	topLeft         int
	topRight        int
	topRow          int
	topLeftRow      int
	topRightRow     int
	leftTable       *leftTable
	topPair         int
	topLeftInMiddle bool // The block at the top left is in the middle of its macroblock.
	allowSkip       bool
	fieldFlag       bool // The decoder would use this type if the stream does not contain it.
}

// cache has the data of a macroblock and of the blocks around it.
type cache struct {
	modes       [cacheLuma]int8 // The modes of the 4x4 blocks, or -1 if a block is not available.
	nonzero     [cacheSize]uint8
	reference   [2][cacheLuma]int8 // The reference pictures, -1 if the block does not use the list, or -2 if it is not available.
	vectors     [2][cacheLuma]vector
	differences [2][cacheLuma][2]uint8 // The differences from the predicted vectors.
	skip        [cacheLuma]bool

	directVectors      [2][4]vector
	directReferences   [2][4]int8
	directPartition    partition
	skipVector         vector
	neighborTransforms int // The number of neighbors with the 8x8 transform.
	neighborSkips      int // The number of neighbors that are not skipped.
	patternTop         int
	patternLeft        int
	topRightVectors    [2][3]vector
	topRightReferences [2][3]int8
	strengths          *strengths
}

// wholeReference is a position in a reference picture for the search with complete pixels.
type wholeReference[P sample] struct {
	pix []P
	at  int
}

// macroblockPicture has the samples of a macroblock and the positions in the reference pictures.
type macroblockPicture[P sample] struct {
	source   [48 * sourceStride]P
	output   [54 * outputStride]P
	sourceAt [3]int
	outputAt [3]int

	// Copies of the results of the intra modes. The encoder uses them again if it selects the mode.
	backup4, backup8               [16 * 16]P
	backupLarge                    [3]block8
	backupSmall                    [15]block4
	backupNonzero4, backupNonzero8 [4][4]uint8
	backupPattern4, backupPattern8 int

	// The coefficients and the sums of the source for the decisions that keep detail.
	sourceLarge   [4]block8
	sourceSmall   [16]block4
	sourceSATD    [32]uint32
	sourceTexture [9]texture
	haveTexture   [9]bool
	haveSATD      [32]bool

	planeAt         [3]int // The position of the macroblock in the source picture.
	referenceCounts [2]int
	references      [2][2 * maxReferences][3]reference[P]
	whole           [2 * maxReferences]wholeReference[P]
	integrals       [2][2 * maxReferences][]uint16
	integralAt      int
	stride          int
}

// macroblock has the tables for all macroblocks and the data of the current macroblock.
type macroblock[P sample] struct {
	position

	types           []macroblockType
	partitions      []partition
	quantizers      []int8
	patterns        []int16 // Bits 0 to 3 are for the luma, bits 4 and 5 for the chroma, bits 8 to 10 for the mean values.
	modes           [][8]int8
	nonzero         [][48]uint8
	chromaModes     []int8
	vectors         [2][]vector
	differences     [2][][8][2]uint8
	references      [2][]int8
	vectors16       [2][2 * maxReferences][]vector // The vectors for each reference. The first entry is for the index -1.
	skips           []uint8
	largeTransforms []bool
	slices          []int32
	fields          []bool
	weightBuffers   [2][]P

	kind           macroblockType
	partition      partition
	subPartitions  [4]partition
	largeTransform bool
	lumaPattern    int
	chromaPattern  int
	mode16         int
	chromaMode     int
	skipIntra      int  // The state of the copies of the intra results: 0 for none, 1 if the coefficients are valid, 2 if not.
	skipMotion     bool // The prediction is complete.
	reencode       bool
	intraOffset    int // The change of the quantizer for the macroblocks of an intra refresh.
	deblock        bool
	overflow       bool // The codes for the coefficients do not permit a level.

	pic   macroblockPicture[P]
	cache cache

	quantizer          int
	chromaQuantizer    int
	lastQuantizer      int
	lastDifference     int
	variableQuantizer  bool
	lossless           bool
	directRead         bool
	directWrite        bool
	trellisLambda      [2][2]int // The indexes are the plane type and intra.
	psyLambda          int
	chromaLambdaOffset int
	distanceBuffers    [2][2][2 * maxReferences][4]int16
	weightBuffersB     [2][2][2 * maxReferences][4]int8
	distances          *[2 * maxReferences][4]int16
	biweights          *[2 * maxReferences][4]int8
	columnToList       [maxReferences + 2]int8 // The index is the reference plus two.
	blindDuplicate     int
	deblockReferences  [2*maxReferences + 2]int8
}

// source returns the samples of the source from a block.
//
// Parameters:
//   - plane: the plane.
//   - offset: the position of the block.
func (m *macroblock[P]) source(plane, offset int) []P {
	return m.pic.source[m.pic.sourceAt[plane]+offset:]
}

// output returns the decoded samples from a block.
//
// Parameters:
//   - plane: the plane.
//   - offset: the position of the block.
func (m *macroblock[P]) output(plane, offset int) []P {
	return m.pic.output[m.pic.outputAt[plane]+offset:]
}

// around returns the decoded samples from the neighbor at the top left of a block. A [predictFunc] needs them.
//
// Parameters:
//   - plane: the plane.
//   - offset: the position of the block.
func (m *macroblock[P]) around(plane, offset int) []P {
	return m.pic.output[m.pic.outputAt[plane]+offset-outputStride-1:]
}

// setRectangle changes a rectangle in the cache.
//
// Parameters:
//   - list: the table.
//   - x, y, width, height: the rectangle in units of four pixels.
//   - v: the new value.
func setRectangle[T any](list *[cacheLuma]T, x, y, width, height int, v T) {
	for row := range height {
		line := list[cacheStart+x+8*(y+row):][:width]
		for i := range line {
			line[i] = v
		}
	}
}

// predictMode4 returns the mode of a 4x4 block that the decoder expects.
//
// Parameters:
//   - index: the block.
func (c *cache) predictMode4(index int) int8 {
	at := cacheIndex[index]
	mode := min(codedMode(c.modes[at-1]), codedMode(c.modes[at-8]))
	if mode < 0 {
		return predictDC
	}
	return mode
}

// predictNonzero returns the number of coefficients of a block that the decoder expects.
//
// Parameters:
//   - index: the block.
func (c *cache) predictNonzero(index int) int {
	at := cacheIndex[index]
	count := int(c.nonzero[at-1]) + int(c.nonzero[at-8])
	if count < 0x80 {
		count = (count + 1) >> 1
	}
	return count & 0x7f
}

// transform8x8Allowed tells if the partitions permit the 8x8 transform.
func (h *coder[P]) transform8x8Allowed() bool {
	if !h.pps.transform8x8 {
		return false
	}
	if h.mb.kind != typeP8x8 {
		return transformAllowed[h.mb.kind]
	}
	return h.mb.subPartitions == [4]partition{partL08x8, partL08x8, partL08x8, partL08x8}
}

// clippedVector returns the vector of a block. The prediction can use the border of the picture, but not more.
//
// Parameters:
//   - list: the list.
//   - x, y: the position of the block in units of four pixels.
//
// The vector is relative to the position of the macroblock.
func (h *coder[P]) clippedVector(list, x, y int) (int, int) {
	v := h.mb.cache.vectors[list][cacheStart+x+8*y]
	return clip(int(v[0]), h.mb.vectorMin[0], h.mb.vectorMax[0]) + 16*x, clip(int(v[1]), h.mb.vectorMin[1], h.mb.vectorMax[1]) + 16*y
}

// lumaPlanes returns the number of planes that have the size of the luma.
func (h *coder[P]) lumaPlanes() int {
	if h.sps.chroma == chroma444 {
		return 3
	}
	return 1
}

// predictOne writes the prediction of a block from one reference picture.
//
// Parameters:
//   - list: the list.
//   - x, y, width, height: the block in units of four pixels.
func (h *coder[P]) predictOne(list, x, y, width, height int) {
	mb := &h.mb
	index := int(mb.cache.reference[list][cacheStart+x+8*y])
	vx, vy := h.clippedVector(list, x, y)
	weights := &h.header.weights[index]
	if list == 1 {
		weights = &[3]weight{}
	}
	for p := range h.lumaPlanes() {
		h.k.moveLuma(
			mb.output(p, 4*y*outputStride+4*x), outputStride, &mb.pic.references[list][index][p], vx, vy, 4*width, 4*height, &weights[p],
		)
	}
	if h.sps.chroma == chroma444 || h.sps.chroma == chroma400 {
		return
	}
	offset := 4*outputStride>>h.chromaShiftY*y + 2*x
	height = 4 * height >> h.chromaShiftY
	h.moveChroma(mb.output(1, offset), mb.output(2, offset), outputStride, &mb.pic.references[list][index][1], index, vx, vy, 2*width, height)
	for p := 1; p < 3; p++ {
		if w := &weights[p]; w.active {
			h.k.weigh(mb.output(p, offset), outputStride, mb.output(p, offset), outputStride, w, 2*width, height)
		}
	}
}

// moveChroma writes the prediction of two chroma blocks for a vector of the luma.
//
// Parameters:
//   - blue, red, stride: gets the predictions, and the distance between their rows.
//   - r: the reference picture of the chroma.
//   - index: the index of the reference picture.
//   - x, y: the vector relative to the macroblock, in quarters of a pixel of the luma.
//   - width, height: the size of the blocks in samples.
func (h *coder[P]) moveChroma(blue, red []P, stride int, r *reference[P], index, x, y, width, height int) {
	// The chroma of the two fields has different positions.
	if h.chromaShiftY&toInt(h.mb.interlaced)&index != 0 {
		y += h.mb.y&1*4 - 2
	}
	h.k.moveChroma(blue, red, stride, r.planes[0], r.at, r.stride, x, 2*y>>h.chromaShiftY, width, height)
}

// predictTwo writes the mean of the predictions from two reference pictures.
//
// Parameters:
//   - x, y, width, height: the block in units of four pixels.
func (h *coder[P]) predictTwo(x, y, width, height int) {
	mb := &h.mb
	at := cacheStart + x + 8*y
	index0, index1 := int(mb.cache.reference[0][at]), int(mb.cache.reference[1][at])
	weightA := int(mb.biweights[index0][index1])
	x0, y0 := h.clippedVector(0, x, y)
	x1, y1 := h.clippedVector(1, x, y)
	size := sizeOf[height][width]
	var buffer0, buffer1 [16 * 16]P
	for p := range h.lumaPlanes() {
		a, strideA := h.k.getLuma(buffer0[:], 16, &mb.pic.references[0][index0][p], x0, y0, 4*width, 4*height, &noWeight)
		b, strideB := h.k.getLuma(buffer1[:], 16, &mb.pic.references[1][index1][p], x1, y1, 4*width, 4*height, &noWeight)
		h.k.average(mb.output(p, 4*y*outputStride+4*x), outputStride, a, strideA, b, strideB, size, weightA)
	}
	if h.sps.chroma == chroma444 || h.sps.chroma == chroma400 {
		return
	}
	rows := 4 * height >> h.chromaShiftY
	h.moveChroma(buffer0[:], buffer0[8:], 16, &mb.pic.references[0][index0][1], index0, x0, y0, 2*width, rows)
	h.moveChroma(buffer1[:], buffer1[8:], 16, &mb.pic.references[1][index1][1], index1, x1, y1, 2*width, rows)
	offset := 4*outputStride>>h.chromaShiftY*y + 2*x
	h.k.average(mb.output(1, offset), outputStride, buffer0[:], 16, buffer1[:], 16, h.chromaSizes[size], weightA)
	h.k.average(mb.output(2, offset), outputStride, buffer0[8:], 16, buffer1[8:], 16, h.chromaSizes[size], weightA)
}

// predictPart writes the prediction of a block.
//
// Parameters:
//   - x, y, width, height: the block in units of four pixels.
func (h *coder[P]) predictPart(x, y, width, height int) {
	at := cacheStart + x + 8*y
	switch {
	case h.mb.cache.reference[0][at] < 0:
		h.predictOne(1, x, y, width, height)
	case h.mb.cache.reference[1][at] < 0 || h.header.kind == sliceP:
		h.predictOne(0, x, y, width, height)
	default:
		h.predictTwo(x, y, width, height)
	}
}

// predictMotion8 writes the prediction of a block of 8x8 pixels.
//
// Parameters:
//   - index: the block.
func (h *coder[P]) predictMotion8(index int) {
	x, y := 2*(index&1), 2*(index>>1)
	part := partL08x8
	if h.header.kind == sliceP {
		part = h.mb.subPartitions[index]
	}
	size := partitionSizes[part]
	width, height := blockWidths[size]/4, blockHeights[size]/4
	for dy := 0; dy < 2; dy += height {
		for dx := 0; dx < 2; dx += width {
			h.predictPart(x+dx, y+dy, width, height)
		}
	}
}

// predictMotion writes the prediction of the macroblock from the reference pictures.
func (h *coder[P]) predictMotion() {
	switch h.mb.partition {
	case part8x8:
		for i := range 4 {
			h.predictMotion8(i)
		}
	case part16x16:
		h.predictPart(0, 0, 4, 4)
	case part16x8:
		h.predictPart(0, 0, 4, 2)
		h.predictPart(0, 2, 4, 2)
	case part8x16:
		h.predictPart(0, 0, 2, 4)
		h.predictPart(2, 0, 2, 4)
	}
}

// allocateMacroblocks allocates the tables for all macroblocks. The threads for different pictures have separate tables.
func (h *coder[P]) allocateMacroblocks() {
	mb, p := &h.mb, h.param
	mb.stride, mb.stride8, mb.stride4 = mb.width, 2*mb.width, 4*mb.width
	mb.interlaced = p.Interlaced
	mb.quantizers = make([]int8, mb.count)
	mb.patterns = make([]int16, mb.count)
	mb.largeTransforms = make([]bool, mb.count)
	mb.slices = make([]int32, mb.count)
	for i := range mb.slices {
		mb.slices[i] = -1
	}
	mb.modes = make([][8]int8, mb.count)
	mb.nonzero = make([][48]uint8, mb.count)
	if p.CABAC {
		mb.skips = make([]uint8, mb.count)
		mb.chromaModes = make([]int8, mb.count)
		for list := range 1 + toInt(p.BFrames > 0) {
			mb.differences[list] = make([][8][2]uint8, mb.count)
		}
	}
	duplicates := 1 + toInt(depthOf[P]() == 8) // The number of copies of references with weights.
	for list := range 2 {
		count := pick(list == 0, p.References, 1+toInt(p.BPyramid != PyramidNone))
		count = min(maxReferences, count) << toInt(p.Interlaced)
		if p.Analysis.WeightedP == weightSmart {
			count = min(maxReferences, count+duplicates)
		}
		for i := 1 - list; i < count; i++ {
			mb.vectors16[list][i] = make([]vector, mb.count+1)
		}
	}
	if p.Analysis.WeightedP > weightNone {
		for i := range pick(p.Analysis.WeightedP == weightSmart, duplicates, 1) {
			mb.weightBuffers[i] = make([]P, h.output.stride*(mb.height*32+2*padRows<<toInt(p.Interlaced)))
		}
	} else if p.Analysis.WeightedP == weightFake {
		mb.weightBuffers[0] = make([]P, h.output.lowStride*(mb.height*8+2*padRows<<toInt(p.Interlaced)))
	}
}

// allocateThread allocates the memory that each thread needs.
//
// Parameters:
//   - first: the first thread.
func (h *coder[P]) allocateThread(first *coder[P]) {
	mb, p := &h.mb, h.param
	for i := range pick(p.Interlaced, 5, 2) {
		for j := range pick(h.sps.chroma == chroma444, 3, 2) {
			h.borders[i][j] = make([]P, h.sps.width*16+32)
		}
	}
	for i := range 1 + toInt(p.Interlaced) {
		switch {
		case !p.SlicedThreads:
			h.strengths[i] = make([]strengths, mb.width)
		case h == first && i == 0:
			// The filter operates after all slices are complete, thus the threads share the table for the picture.
			h.strengths[0] = make([]strengths, mb.count)
		default:
			h.strengths[i] = first.strengths[0]
		}
		h.strengths[1] = h.strengths[i]
	}
	h.scratch.half = make([]int32, 16*mb.width+80)
}

// initSliceTables prepares the tables for a new slice.
func (h *coder[P]) initSliceTables() {
	mb, f := &h.mb, h.output
	mb.vectors, mb.references = f.vectors, f.references
	mb.vectors16[0][0] = f.vectors16
	mb.types, mb.partitions, mb.fields = f.types, f.partitions, f.interlaced
	f.referenceCounts = h.referenceCounts
	for i := range h.referenceCounts[0] {
		f.referencePOC[0][i] = h.references[0][i].poc
	}
	switch h.header.kind {
	case sliceB:
		for i := range h.referenceCounts[1] {
			f.referencePOC[1][i] = h.references[1][i].poc
		}
		column := h.references[1][0]
		mb.columnToList[0], mb.columnToList[1] = -2, -1
		for i := range column.referenceCounts[0] {
			mb.columnToList[i+2] = -2
			for j := range h.referenceCounts[0] {
				if h.references[0][j].poc == column.referencePOC[0][i] {
					mb.columnToList[i+2] = int8(j)
					break
				}
			}
		}
	case sliceP:
		if h.header.disableDeblocking != 1 && h.param.Analysis.WeightedP == weightSmart {
			// Copies of a picture with different weights are the same picture for the filter.
			mb.deblockReferences[0], mb.deblockReferences[1] = -2, -1
			for i := range h.referenceCounts[0] << toInt(h.header.mbaff) {
				if mb.interlaced {
					mb.deblockReferences[i+2] = int8(h.references[0][i>>1].number&63<<1 + i&1)
				} else {
					mb.deblockReferences[i+2] = int8(h.references[0][i].number & 63)
				}
			}
		}
	}
	for list := range mb.cache.reference {
		for i := range mb.cache.reference[list] {
			mb.cache.reference[list][i] = -2
		}
	}
	if h.referenceCounts[0] > 0 {
		r := h.references[0][0]
		for field := range 1 + toInt(h.header.mbaff) {
			delta := f.poc + f.deltaPOC[field] - r.poc - r.deltaPOC[field]
			f.inversePOC[field] = int16((256 + delta/2) / delta)
		}
	}
	for _, i := range [4]int{6, 9, 12, 14} {
		mb.neighbors4[i] = hasAll
	}
	for _, i := range [5]int{3, 7, 11, 13, 15} {
		mb.neighbors4[i] = hasLeft | hasTop | hasTopLeft
	}
	mb.neighbors8[3] = hasLeft | hasTop | hasTopLeft
}

// initThreadTables prepares the settings of the macroblocks for a new slice.
func (h *coder[P]) initThreadTables() {
	mb, a, kind := &h.mb, &h.param.Analysis, h.header.kind
	mb.motion, mb.subpixel = a.Motion, a.Subpixel
	if kind == sliceB && (mb.subpixel == 6 || mb.subpixel == 8) {
		mb.subpixel--
	}
	mb.chromaMotion = a.ChromaMotion && (kind == sliceP && mb.subpixel >= 5 || kind == sliceB && mb.subpixel >= 9)
	mb.decimate = kind == sliceB || a.Decimate && kind != sliceI
	mb.previous = -1
	mb.pic.sourceAt = [3]int{0, 16 * sourceStride, 16*sourceStride + 8}
	mb.pic.outputAt = [3]int{2 * outputStride, 20 * outputStride, 20*outputStride + 16}
	if h.sps.chroma == chroma444 {
		mb.pic.sourceAt[2], mb.pic.outputAt[2] = 32*sourceStride, 38*outputStride
	}
}

// pixelOffset returns the position of the current macroblock in a plane, relative to the first sample.
//
// Parameters:
//   - stride: the distance between two rows of the plane.
//   - height: the number of rows of a macroblock.
//   - mbaff: the picture has pairs of macroblocks.
func (m *macroblock[P]) pixelOffset(stride, height int, mbaff bool) int {
	if mbaff && m.interlaced {
		return 16*m.x + height*(m.y&^1)*stride + m.y&1*stride
	}
	return 16*m.x + height*m.y*stride
}

// loadPlane copies the source of a macroblock and the decoded samples around it. It also finds the positions in the reference
// pictures.
//
// Parameters:
//   - plane: the plane.
//   - pairs: the plane has pairs of chroma samples.
//   - mbaff: the picture has pairs of macroblocks.
func (h *coder[P]) loadPlane(plane int, pairs, mbaff bool) {
	mb := &h.mb
	pic := &mb.pic
	fields := mbaff && mb.interlaced
	height := 16
	if pairs {
		height >>= h.chromaShiftY
	}
	stride := h.output.stride
	offset := mb.pixelOffset(stride, height, mbaff) + h.output.at[plane]
	at := [2]int{offset, offset} // The positions in the same field and in the opposite field.
	border := toInt(mb.y&1 == 0)
	if mbaff {
		border = pick(mb.y&1 != 0, 2, 4)
	}
	if fields {
		border = 3 + mb.y&1
		at[1] += (1 - 2*(mb.y&1)) * stride
	}
	step := stride << toInt(fields)
	pic.stride, pic.planeAt[plane] = step, offset
	above := h.borders[border][plane][borderStart+16*mb.x-9:]
	source := h.source.planes[plane][offset:]
	out := pic.outputAt[plane]
	if pairs {
		separate(mb.source(1, 0), sourceStride, mb.source(2, 0), sourceStride, source, step, 8, height)
		copy(pic.output[out-outputStride:][:8], above[9:])
		copy(pic.output[pic.outputAt[2]-outputStride:][:8], above[9+8:])
		pic.output[out-outputStride-1], pic.output[pic.outputAt[2]-outputStride-1] = above[0], above[8]
	} else {
		h.k.copy(mb.source(plane, 0), sourceStride, source, step, 16, 16)
		copy(pic.output[out-outputStride:][:24], above[9:])
		pic.output[out-outputStride-1] = above[8]
	}
	if mbaff || mb.reencode {
		left := h.output.planes[plane][offset-2:]
		for y := range height {
			a, b := left[y*step], left[y*step+1]
			if pairs {
				pic.output[out-1+y*outputStride], pic.output[pic.outputAt[2]-1+y*outputStride] = a, b
			} else {
				pic.output[out-1+y*outputStride] = b
			}
		}
	}
	for list := range 1 + toInt(h.header.kind == sliceB) {
		for j := range pic.referenceCounts[list] {
			r := &pic.references[list][j][plane]
			f := h.references[list][j>>toInt(fields)]
			r.planes = &f.filtered[plane]
			if fields {
				r.planes = &f.fieldFiltered[plane]
			}
			r.at, r.stride = at[j&1], step
			if plane == 0 && list == 0 {
				pic.whole[j] = wholeReference[P]{r.planes[0], r.at}
				if h.header.weights[j][0].active {
					pic.whole[j].pix = h.source.weighted[j>>toInt(fields)]
				}
			}
		}
	}
}

// findNeighbors finds the macroblocks around the current macroblock.
//
// Parameters:
//   - x, y: the position of the macroblock.
//   - mbaff: the picture has pairs of macroblocks.
func (h *coder[P]) findNeighbors(x, y int, mbaff bool) {
	mb := &h.mb
	fields := mbaff && mb.interlaced
	shift := toInt(fields)
	topRow := y - 1<<shift
	top := topRow*mb.stride + x
	mb.x, mb.y, mb.at = x, y, y*mb.stride+x
	mb.at8, mb.at4 = 2*(y*mb.stride8+x), 4*(y*mb.stride4+x)
	mb.neighbors, mb.neighborsIntra, mb.neighborsFrame = 0, 0, 0
	mb.top, mb.topRow, mb.left, mb.topLeft, mb.topRight = -1, -1, [2]int{-1, -1}, -1, -1
	mb.typeTop, mb.typeLeft, mb.typeTopLeft, mb.typeTopRight = -1, [2]macroblockType{-1, -1}, -1, -1
	mb.leftTable, mb.topLeftInMiddle = &leftTables[3], false
	topLeftRow, topRightRow := topRow, topRow
	left := [2]int{mb.at - 1, mb.at - 1}
	mb.left8, mb.left4 = [2]int{mb.at8 - 2, mb.at8 - 2}, [2]int{mb.at4 - 4, mb.at4 - 4}
	if mbaff {
		mb.topPair, mb.topLeftRow, mb.topRightRow = mb.at-2*mb.stride, -1, -1
		mixed := x > 0 && fields != mb.fields[mb.at-1]
		// second moves the lower half of the left side to the second macroblock of the pair.
		second := func() {
			mb.leftTable = &leftTables[2]
			left[1] += mb.stride
			mb.left8[1] += 2 * mb.stride8
			mb.left4[1] += 4 * mb.stride4
		}
		if y&1 != 0 {
			if mixed {
				first := mb.at - 1 - mb.stride
				left = [2]int{first, first}
				mb.left8 = [2]int{mb.at8 - 2 - 2*mb.stride8, mb.at8 - 2 - 2*mb.stride8}
				mb.left4 = [2]int{mb.at4 - 4 - 4*mb.stride4, mb.at4 - 4 - 4*mb.stride4}
				if fields {
					second()
				} else {
					mb.leftTable, mb.topLeftInMiddle = &leftTables[1], true
					topLeftRow++
				}
			}
			if !fields {
				topRightRow = -1
			}
		} else {
			if fields && top >= 0 {
				if !mb.fields[top] {
					top += mb.stride
					topRow++
				}
				if x > 0 {
					topLeftRow += toInt(!mb.fields[mb.stride*topLeftRow+x-1])
				}
				if x < mb.width-1 {
					topRightRow += toInt(!mb.fields[mb.stride*topRightRow+x+1])
				}
			}
			if mixed {
				if fields {
					second()
				} else {
					mb.leftTable = &leftTables[0]
				}
			}
		}
	}
	// use marks a neighbor as available and returns its type.
	use := func(at int, flag uint) macroblockType {
		kind := mb.types[at]
		mb.neighborsFrame |= flag
		if int(mb.slices[at]) == h.header.first {
			mb.neighbors |= flag
			if !h.param.ConstrainedIntra || kind.intra() {
				mb.neighborsIntra |= flag
			}
		}
		return kind
	}
	if x > 0 {
		mb.left = left
		mb.typeLeft[0] = use(left[0], hasLeft)
		mb.typeLeft[1] = mb.types[left[1]]
	}
	// The slice of a different thread is not complete.
	if h.sliceStart>>shift == y>>shift {
		return
	}
	if top >= 0 {
		mb.top, mb.topRow, mb.typeTop = top, topRow, use(top, hasTop)
	}
	if x > 0 && topLeftRow >= 0 {
		mb.topLeft, mb.topLeftRow = mb.stride*topLeftRow+x-1, topLeftRow
		mb.typeTopLeft = use(mb.topLeft, hasTopLeft)
	}
	if x < mb.width-1 && topRightRow >= 0 {
		mb.topRight, mb.topRightRow = mb.stride*topRightRow+x+1, topRightRow
		mb.typeTopRight = use(mb.topRight, hasTopRight)
	}
}

// loadMacroblock fills the cache for a new macroblock.
//
// Parameters:
//   - x, y: the position of the macroblock.
func (h *coder[P]) loadMacroblock(x, y int) {
	mb := &h.mb
	c := &mb.cache
	mbaff := h.header.mbaff
	h.findNeighbors(x, y, mbaff)
	c.strengths = h.strengthsAt(x, y)
	h.loadCounts(mbaff)
	if h.pps.transform8x8 {
		c.neighborTransforms = toInt(mb.neighbors&hasLeft != 0 && mb.largeTransforms[max(mb.left[0], 0)]) +
			toInt(mb.neighbors&hasTop != 0 && mb.largeTransforms[max(mb.top, 0)])
	}
	if mbaff {
		shift := toInt(mb.interlaced)
		mb.pic.referenceCounts = [2]int{h.referenceCounts[0] << shift, h.referenceCounts[1] << shift}
	}
	h.loadPictures(mbaff)
	lists := [3]int{sliceP: 1, sliceB: 2, sliceI: 0}[h.header.kind]
	for list := range lists {
		h.loadVectors(list, mbaff)
		if h.param.CABAC {
			h.loadDifferences(list, mbaff)
		}
		if mbaff {
			h.scaleNeighbors(list)
		}
	}
	h.loadSkips(mbaff)
	if h.header.kind == sliceP {
		c.skipVector = h.predictSkipVector()
	}
	h.loadBlockNeighbors()
}

// loadCounts loads the numbers of coefficients, the patterns, and the intra modes of the neighbors.
//
// Parameters:
//   - mbaff: the picture has pairs of macroblocks.
func (h *coder[P]) loadCounts(mbaff bool) {
	mb := &h.mb
	c := &mb.cache
	c.patternTop, c.patternLeft = -1, -1
	for i := range 4 {
		c.modes[cacheStart-8+i] = -1
		c.modes[cacheStart-1+8*i] = -1
		for p := range 3 {
			c.nonzero[p*cacheLuma+cacheStart-8+i] = 0x80
			c.nonzero[p*cacheLuma+cacheStart-1+8*i] = 0x80
		}
	}
	if mb.neighbors&hasTop != 0 {
		c.patternTop = int(mb.patterns[mb.top])
		copy(c.modes[cacheStart-8:][:4], mb.modes[mb.top][:])
		counts := &mb.nonzero[mb.top]
		copy(c.nonzero[cacheStart-8:][:4], counts[12:])
		last := 16>>h.chromaShiftY - 4
		copy(c.nonzero[cacheLuma+cacheStart-8:][:4], counts[16+last:])
		copy(c.nonzero[2*cacheLuma+cacheStart-8:][:4], counts[32+last:])
	}
	if mb.neighbors&hasLeft == 0 {
		return
	}
	t := mb.leftTable
	c.patternLeft = int(mb.patterns[mb.left[0]])
	if mbaff {
		top := int(mb.patterns[mb.left[0]]) >> (t.vectors[0] &^ 1) & 2
		bottom := int(mb.patterns[mb.left[1]]) >> (t.vectors[2] &^ 1) & 2
		c.patternLeft = c.patternLeft&^15 | bottom<<2 | top
	}
	for i := range 4 {
		neighbor := mb.left[i>>1]
		at := cacheStart - 1 + 8*i
		c.modes[at] = mb.modes[neighbor][t.intra[i]]
		counts := &mb.nonzero[neighbor]
		c.nonzero[at] = counts[t.nonzero[i]]
		if h.sps.chroma >= chroma422 {
			offset := int(t.nonzero[i]) + 4>>h.chromaShiftX - 4
			c.nonzero[cacheLuma+at] = counts[16+offset]
			c.nonzero[2*cacheLuma+at] = counts[32+offset]
		} else if i < 2 {
			counts = &mb.nonzero[mb.left[i]]
			c.nonzero[cacheLuma+at] = counts[t.nonzeroChroma[i]]
			c.nonzero[2*cacheLuma+at] = counts[t.nonzeroChroma[i+2]]
		}
	}
}

// loadPictures loads the samples of all planes.
//
// Parameters:
//   - mbaff: the picture has pairs of macroblocks.
func (h *coder[P]) loadPictures(mbaff bool) {
	mb := &h.mb
	pairs := h.sps.chroma == chroma420 || h.sps.chroma == chroma422
	if !mbaff {
		// The last column of the macroblock before is the left neighbor.
		for p := range pick(h.sps.chroma == chroma400, 1, 3) {
			last, rows := 15, 16
			if p > 0 && pairs {
				last, rows = 7, 16>>h.chromaShiftY
			}
			at := mb.pic.outputAt[p]
			for y := range rows {
				mb.pic.output[at-1+y*outputStride] = mb.pic.output[at+last+y*outputStride]
			}
		}
	}
	h.loadPlane(0, false, mbaff)
	switch {
	case pairs:
		h.loadPlane(1, true, mbaff)
	case h.sps.chroma == chroma444:
		h.loadPlane(1, false, mbaff)
		h.loadPlane(2, false, mbaff)
	}
	if h.output.integral != nil {
		mb.pic.integralAt = h.output.at[0] + 16*(mb.x+mb.y*h.output.stride)
		for list := range 2 {
			for i := range mb.pic.referenceCounts[list] {
				mb.pic.integrals[list][i] = h.references[list][i].integral
			}
		}
	}
}

// loadVectors loads the vectors and the reference pictures of the neighbors.
//
// Parameters:
//   - list: the list.
//   - mbaff: the picture has pairs of macroblocks.
func (h *coder[P]) loadVectors(list int, mbaff bool) {
	mb := &h.mb
	references, vectors := &mb.cache.reference[list], &mb.cache.vectors[list]
	stride8, stride4 := mb.stride8, mb.stride4
	allReferences, allVectors := mb.references[list], mb.vectors[list]
	top8 := (2*mb.topRow+1)*stride8 + 2*mb.x
	top4 := (4*mb.topRow+3)*stride4 + 4*mb.x

	at := cacheStart - 1 - 8
	references[at], vectors[at] = -2, vector{}
	if mb.neighbors&hasTopLeft != 0 {
		at8, at4 := top8-1, top4-1
		if mbaff {
			at8 = 2*(stride8*mb.topLeftRow+mb.x-1) + 1 + stride8
			at4 = 4*(stride4*mb.topLeftRow+mb.x-1) + 3 + 3*stride4
			if mb.topLeftInMiddle {
				at4 -= 2 * stride4
				at8 -= stride8
			}
		}
		references[at], vectors[at] = allReferences[at8], allVectors[at4]
	}

	at = cacheStart - 8
	if mb.neighbors&hasTop != 0 {
		references[at], references[at+1] = allReferences[top8], allReferences[top8]
		references[at+2], references[at+3] = allReferences[top8+1], allReferences[top8+1]
		copy(vectors[at:][:4], allVectors[top4:])
	} else {
		for i := at; i < at+4; i++ {
			references[i], vectors[i] = -2, vector{}
		}
	}

	at = cacheStart + 4 - 8
	references[at] = -2
	if mb.neighbors&hasTopRight != 0 {
		at8, at4 := top8+2, top4+4
		if mbaff {
			at8 = 2*(stride8*mb.topRightRow+mb.x+1) + stride8
			at4 = 4*(stride4*mb.topRightRow+mb.x+1) + 3*stride4
		}
		references[at], vectors[at] = allReferences[at8], allVectors[at4]
	}

	t := mb.leftTable
	for i := range 4 {
		at = cacheStart - 1 + 8*i
		if mb.neighbors&hasLeft == 0 {
			references[at], vectors[at] = -2, vector{}
			continue
		}
		references[at] = allReferences[mb.left8[i>>1]+1+stride8*t.references[i]]
		vectors[at] = allVectors[mb.left4[i>>1]+3+stride4*t.vectors[i]]
	}

	if !mbaff || mb.neighbors&hasLeft == 0 {
		return
	}
	// Some blocks do not have a neighbor at the top right. They use a block of the left macroblock.
	right, rightVectors := &mb.cache.topRightReferences[list], &mb.cache.topRightVectors[list]
	switch field := mb.fields[mb.at-1]; {
	case mb.interlaced && !field:
		for i := range 3 {
			half := i >> 1
			right[i] = allReferences[mb.left8[half]+1+stride8*(i&1)]
			rightVectors[i] = allVectors[mb.left4[half]+3+stride4*(t.vectors[i]+1)]
		}
	case !mb.interlaced && field:
		for i := range 3 {
			right[i] = allReferences[mb.left8[0]+1+stride8*2+stride8*t.references[i]]
			rightVectors[i] = allVectors[mb.left4[0]+3+stride4*4+stride4*t.vectors[i]]
		}
	}
}

// loadDifferences loads the differences of the vectors of the neighbors.
//
// Parameters:
//   - list: the list.
//   - mbaff: the picture has pairs of macroblocks.
func (h *coder[P]) loadDifferences(list int, mbaff bool) {
	mb := &h.mb
	all, differences := mb.differences[list], &mb.cache.differences[list]
	above := differences[cacheStart-8:][:4]
	if mb.neighbors&hasTop != 0 {
		copy(above, all[mb.top][:])
	} else {
		clear(above)
	}
	for i := range 4 {
		at := cacheStart - 1 + 8*i
		differences[at] = [2]uint8{}
		if mb.neighbors&hasLeft != 0 && (!mbaff || mb.cache.reference[list][cacheStart-1+16*(i>>1)] >= 0) {
			differences[at] = all[mb.left[i>>1]][mb.leftTable.intra[i]]
		}
	}
}

// scaleNeighbors changes the vectors of neighbors that have a different type from fields to frames or from frames to fields.
//
// Parameters:
//   - list: the list.
func (h *coder[P]) scaleNeighbors(list int) {
	mb := &h.mb
	c := &mb.cache
	different := func(at int) bool { return at >= 0 && mb.fields[at] != mb.interlaced }
	scale := func(reference *int8, v *vector, difference *[2]uint8) {
		if *reference < 0 {
			return
		}
		if mb.interlaced {
			*reference <<= 1
			v[1] /= 2
			difference[1] >>= 1
		} else {
			*reference >>= 1
			v[1] *= 2
			difference[1] <<= 1
		}
	}
	cached := func(at int) { scale(&c.reference[list][at], &c.vectors[list][at], &c.differences[list][at]) }
	if different(mb.topLeft) {
		cached(cacheStart - 1 - 8)
	}
	if different(mb.top) {
		for i := range 4 {
			cached(cacheStart + i - 8)
		}
	}
	if different(mb.topRight) {
		cached(cacheStart + 4 - 8)
	}
	if different(mb.left[0]) {
		for i := range 4 {
			cached(cacheStart - 1 + 8*i)
		}
		for i := range 3 {
			scale(&c.topRightReferences[list][i], &c.topRightVectors[list][i], &c.differences[list][i])
		}
	}
}

// loadSkips finds the neighbors without data in the stream.
//
// Parameters:
//   - mbaff: the picture has pairs of macroblocks.
func (h *coder[P]) loadSkips(mbaff bool) {
	mb := &h.mb
	c := &mb.cache
	if mbaff && mb.x == 0 && mb.y&1 == 0 {
		mb.fieldFlag = mb.top >= h.header.first && mb.fields[max(mb.top, 0)]
	}
	// If both macroblocks of a pair are skipped, the stream does not contain the type of the pair.
	mb.allowSkip = !(mbaff && mb.interlaced != mb.fieldFlag && mb.y&1 != 0 && mb.types[mb.at-mb.stride].skip())
	if h.param.CABAC {
		if mbaff {
			c.neighborSkips = h.countPairSkips()
		} else {
			c.neighborSkips = toInt(mb.neighbors&hasLeft != 0 && !mb.typeLeft[0].skip()) +
				toInt(mb.neighbors&hasTop != 0 && !mb.typeTop.skip())
		}
	}
	if h.header.kind != sliceB {
		return
	}
	field := toInt(mb.interlaced)
	mb.biweights = &mb.weightBuffersB[field][field&mb.y]
	mb.distances = &mb.distanceBuffers[field][field&mb.y]
	if !h.param.CABAC {
		return
	}
	setRectangle(&c.skip, 0, 0, 4, 4, false)
	var left [2]uint8
	shifts := [2]int{1, 3}
	if mb.neighbors&hasLeft != 0 {
		left = [2]uint8{mb.skips[mb.left[0]], mb.skips[mb.left[1]]}
		if mbaff {
			shifts = [2]int{1 + mb.leftTable.vectors[0]&^1, 1 + mb.leftTable.vectors[2]&^1}
		}
	}
	c.skip[cacheIndex[0]-1] = left[0]>>shifts[0]&1 != 0
	c.skip[cacheIndex[8]-1] = left[1]>>shifts[1]&1 != 0
	var top uint8
	if mb.neighbors&hasTop != 0 {
		top = mb.skips[mb.top]
	}
	c.skip[cacheIndex[0]-8] = top&4 != 0
	c.skip[cacheIndex[4]-8] = top&8 != 0
}

// countPairSkips returns the number of neighbors that are not skipped in a picture with pairs of macroblocks.
func (h *coder[P]) countPairSkips() int {
	// The decoder does not know the type of the current pair, thus the neighbors are the neighbors for the predicted type.
	mb := &h.mb
	at := mb.x + mb.y&^1*mb.stride
	left, top := at-1, mb.x+(mb.y-1)*mb.stride
	if mb.y&1 != 0 && mb.x > 0 && mb.fieldFlag == mb.fields[left] {
		left += mb.stride
	}
	inSlice := func(at int) bool { return int(mb.slices[at]) == h.header.first }
	if mb.fieldFlag {
		top = at - mb.stride
		if mb.y&1 == 0 && top >= 0 && inSlice(top) && mb.fields[top] {
			top -= mb.stride
		}
	}
	return toInt(mb.x > 0 && inSlice(max(left, 0)) && !mb.types[max(left, 0)].skip()) +
		toInt(top >= 0 && inSlice(max(top, 0)) && !mb.types[max(top, 0)].skip())
}

// loadBlockNeighbors finds the neighbors that each block can use for the intra prediction.
func (h *coder[P]) loadBlockNeighbors() {
	mb := &h.mb
	intra := mb.neighborsIntra
	top, left := intra&hasTop != 0, intra&hasLeft != 0
	mb.neighbors4[0] = intra&(hasTop|hasLeft|hasTopLeft) | pick(top, hasTopRight, 0)
	mb.neighbors8[0] = mb.neighbors4[0]
	mb.neighbors4[1] = hasLeft | pick(top, hasTop|hasTopLeft|hasTopRight, 0)
	mb.neighbors4[4] = mb.neighbors4[1]
	mb.neighbors8[2] = hasTop | hasTopRight | pick(left, hasLeft|hasTopLeft, 0)
	mb.neighbors4[2], mb.neighbors4[8], mb.neighbors4[10] = mb.neighbors8[2], mb.neighbors8[2], mb.neighbors8[2]
	mb.neighbors8[1] = hasLeft | intra&hasTopRight | pick(top, hasTop|hasTopLeft, 0)
	mb.neighbors4[5] = mb.neighbors8[1]
}
