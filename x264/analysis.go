// The decision about the types of macroblocks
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

// Ported to Go from encoder/analyse.c in x264 core 165, commit b35605ac.

package x264

import (
	"math"

	"github.com/avsuite-go/ffmpeg/internal/libm"
)

// listAnalysis has the results of the searches for one list.
type listAnalysis[P sample] struct {
	whole      motion[P] // The best vector for the macroblock.
	pair       motion[P] // The vector for the macroblock if it uses both lists.
	parts8x8   [4]motion[P]
	parts16x8  [2]motion[P]
	parts8x16  [2]motion[P]
	parts4x4   [4][4]motion[P]
	parts8x4   [4][2]motion[P]
	parts4x8   [4][2]motion[P]
	exact16x16 int
	cost8x8    int
	cost16x8   int
	cost8x16   int

	// The costs for each block of 8x8 pixels.
	cost4x4, cost8x4, cost4x8 [4]int

	// The vectors for each reference picture: first for the macroblock, and then for the blocks of 8x8 pixels.
	candidates [2 * maxReferences][5]vector
}

// analysis is the decision about the type of a macroblock. The costs are for the comparison of the prediction with the source, or
// for the real error and number of bits. The encoder starts with the first and continues with the second if the program selected
// this.
type analysis[P sample] struct {
	*coder[P]

	lambda         int // The cost of a bit for the comparisons.
	lambda2        int // The cost of a bit in units of the squared error.
	quantizer      int
	vectorCosts    []uint16
	referenceCosts [2]*[33]uint16
	exact          int  // 0 for the comparisons, 1 for the real cost of types, 2 also for modes and vectors, 3 also for quantizers.
	earlyStop      bool // Do not measure types that are probably not good.

	fastIntra     bool // An intra macroblock is not probable.
	forceIntra    bool // The macroblock is in the column of an intra refresh.
	avoidTopRight bool // The samples at the top right are not refreshed.
	trySkip       bool

	cost16     int
	cost16Dirs [7]int
	mode16     int
	cost8      int
	pattern8   int
	cost8Dirs  [4][16]uint16
	modes8     [4]int8
	cost4      int
	modes4     [16]int8
	costPCM    int
	costChroma int
	chromaDirs [7]int
	chromaMode int

	lists           [2]listAnalysis[P]
	costPair        int // The cost of a macroblock that uses both lists.
	costDirect      int
	costPair8x8     int
	costDirect8x8   [4]int
	satd8x8         [3][4]int // The comparisons without other costs. The first index is 2 for both lists.
	estimate16x8    [2]int
	estimate8x16    [2]int
	costPair16x8    int
	costPair8x16    int
	exactPair       int
	exactDirect     int
	exactPair16x8   int
	exactPair8x16   int
	exactPair8x8    int
	partitions16x8  [2]partition
	partitions8x16  [2]partition
	type16x8        macroblockType
	type8x16        macroblockType
	directAvailable bool
}

// These are the numbers of bits for the types. The first two tables have macroblocks in B slices, and the others have the parts of
// 8x8 blocks.
var (
	typeBitsB     = [macroblockTypes]uint8{9, 9, 9, 9, 0, 0, 0, 1, 3, 7, 7, 7, 3, 7, 7, 7, 5, 9, 0}
	typeBits16x8  = [17]uint8{0, 0, 0, 0, 0, 0, 0, 0, 5, 7, 7, 7, 5, 7, 9, 9, 9}
	partitionBits = [13]uint8{7, 5, 5, 3, 7, 5, 7, 3, 7, 7, 7, 5, 1}
	partitionP    = [4]uint8{5, 3, 3, 1}
)

// initCosts calculates the costs of vectors and references for all quantizers that the encoder can use.
func (h *coder[P]) initCosts() {
	count := 8 * h.param.Analysis.VectorRange << toInt(h.param.Interlaced)
	sizes := make([]float32, count+1)
	sizes[0] = 0.718
	for i := 1; i <= count; i++ {
		sizes[i] = float32(libm.Log232(float32(i+1))*2) + 1.718
	}
	for q := min(h.param.Rate.QuantizerMin, maxQuantizerSpec[P]()); q <= h.param.Rate.QuantizerMax; q++ {
		h.initQuantizerCosts(sizes, q)
	}
	h.initQuantizerCosts(sizes, lookaheadQuantizer[P]())
}

// lookaheadQuantizer returns the quantizer for the costs of the lookahead.
func lookaheadQuantizer[P sample]() int { return 12 + quantizerOffset[P]() }

// initQuantizerCosts calculates the costs for one quantizer.
//
// Parameters:
//   - sizes: the number of bits for each component of a vector.
//   - q: the quantizer.
func (h *coder[P]) initQuantizerCosts(sizes []float32, q int) {
	c, middle := h.costs, len(sizes)-1
	if c.vectors[q] != nil {
		return
	}
	lambda := int(lambdaTable[q])
	costs := make([]uint16, 2*middle+1)
	for i, size := range sizes {
		v := uint16(min(int(float32(float32(lambda)*size)+0.5), math.MaxUint16))
		costs[middle-i], costs[middle+i] = v, v
	}
	c.vectors[q] = costs
	for i := 1; i < 3; i++ {
		for j := range c.references[q][i] {
			c.references[q][i][j] = uint16(min(lambda*truncatedSize(i, j), math.MaxUint16))
		}
	}
	if h.param.Analysis.Motion >= MotionExhaustive {
		for j := range 4 {
			whole := make([]uint16, middle/2+1)
			for i := range middle / 2 {
				whole[i] = costs[4*i+j]
			}
			c.wholeVectors[q][j] = whole
		}
	}
}

// weighReferences calculates the reference pictures with weights.
//
// Parameters:
//   - end: the last row that the macroblocks of the current row can use.
func (h *coder[P]) weighReferences(end int) {
	count := h.referenceCounts[0]
	for j := range count {
		if !h.header.weights[j][0].active {
			continue
		}
		f := h.references[0][j]
		pad := padRows << toInt(h.param.Interlaced)
		height := min(16+end+pad, f.lines[0]+2*pad) - h.source.weightedRows
		at := f.at[0] + (h.source.weightedRows-pad)*f.stride - padColumns
		h.source.weightedRows += height
		if height > 0 {
			for k := j; k < count; k++ {
				if w := &h.header.weights[k][0]; w.active {
					h.k.weigh(h.source.weighted[k][at:], f.stride, f.filtered[0][0][at:], f.stride, w, f.width+2*padColumns, height)
				}
			}
		}
		return
	}
}

// loadCosts selects the costs for the quantizer.
func (a *analysis[P]) loadCosts() {
	a.vectorCosts = a.costs.vectors[a.quantizer]
	for list := range 2 {
		a.referenceCosts[list] = &a.costs.references[a.quantizer][clip(a.header.counts[list]-1, 0, 2)]
	}
}

// setQuantizer selects the quantizer of the macroblock.
//
// Parameters:
//   - q: the quantizer.
func (a *analysis[P]) setQuantizer(q int) {
	h, mb := a.coder, &a.coder.mb
	limit := maxQuantizerSpec[P]()
	chroma := int(h.chromaQuantizer[min(q, limit)]) + max(q-limit, 0)
	a.lambda, a.lambda2 = int(lambdaTable[q]), int(lambda2Table[q])
	mb.trellis = toInt(h.param.Analysis.Trellis > 1 && a.exact > 0)
	if h.param.Analysis.Trellis != 0 {
		for intra := range 2 {
			mb.trellisLambda[0][intra] = int(trellisLambda2Table[intra][q])
			mb.trellisLambda[1][intra] = int(trellisLambda2Table[intra][chroma])
		}
	}
	mb.psyLambda = a.lambda
	mb.chromaLambdaOffset = 256
	if h.param.Analysis.Psy {
		mb.chromaLambdaOffset = int(chromaLambda2Offsets[min(q-chroma+12, len(chromaLambda2Offsets)-1)])
	}
	if q > limit {
		h.noiseOffsets, h.noiseSums, h.noiseCount = &h.matrices.emergency[q-limit-1], &h.noiseSumBuffer[1], &h.noiseCounts[1]
		mb.reduceNoise = true
		q = limit // The quantizers above the standard are only for the costs.
	} else {
		h.noiseOffsets, h.noiseSums, h.noiseCount = &h.denoiseOffsets, &h.noiseSumBuffer[0], &h.noiseCounts[0]
		mb.reduceNoise = false
	}
	a.quantizer, mb.quantizer = q, q
	mb.chromaQuantizer = int(h.chromaQuantizer[q])
}

// init prepares the decision for a macroblock.
//
// Parameters:
//   - q: the quantizer.
func (a *analysis[P]) init(q int) {
	h, mb, p := a.coder, &a.coder.mb, &a.coder.param.Analysis
	quality := p.Subpixel - toInt(h.header.kind == sliceB)
	a.exact = toInt(quality >= 6) + toInt(quality >= 8) + toInt(p.Subpixel >= 10)
	mb.deblock = p.Subpixel >= 9 && h.header.disableDeblocking != 1
	a.earlyStop = p.Subpixel < 11
	a.setQuantizer(q)

	mb.largeTransform = false
	a.cost16, a.cost8, a.cost4, a.costChroma = mostCost, mostCost, mostCost, 0
	if h.chromaFormat() != chroma400 {
		a.costChroma = mostCost
	}
	// The comparisons do not permit a correct decision for macroblocks without compression.
	a.costPCM = mostCost
	if h.param.AVCIntraClass == 0 && mb.psyRD == 0 && a.exact > 0 {
		size := 256 * depthOf[P]()
		if h.chromaFormat() != chroma400 {
			size += 2 * (size >> (h.chromaShiftX + h.chromaShiftY))
		}
		a.costPCM = min(scaleBits(size+16, a.lambda2), mostCost)
	}
	a.fastIntra, a.avoidTopRight = false, false
	switch {
	case mb.lossless:
		mb.skipIntra = 0
	case a.exact > 0:
		mb.skipIntra = 2
	default:
		mb.skipIntra = toInt(p.Trellis == 0 && p.NoiseReduction == 0)
	}
	if h.header.kind != sliceI {
		a.initInter()
	}
}

// initInter prepares the decision for a macroblock that can use reference pictures.
func (a *analysis[P]) initInter() {
	h, mb := a.coder, &a.coder.mb
	a.initVectorLimits()

	for list := range a.lists {
		l := &a.lists[list]
		l.whole.cost, l.exact16x16, l.cost8x8, l.cost16x8, l.cost8x16 = mostCost, mostCost, mostCost, mostCost, mostCost
	}
	if h.header.kind == sliceB {
		a.costDirect8x8 = [4]int{mostCost, mostCost, mostCost, mostCost}
		a.exactPair, a.exactDirect, a.exactPair8x8, a.exactPair16x8, a.exactPair8x16 = mostCost, mostCost, mostCost, mostCost, mostCost
		a.costPair, a.costDirect, a.costPair8x8, a.costPair16x8, a.costPair8x16 = mostCost, mostCost, mostCost, mostCost, mostCost
	} else if h.param.Analysis.Inter&PartitionP4x4 != 0 {
		l := &a.lists[0]
		for i := range 4 {
			l.cost4x4[i], l.cost8x4[i], l.cost4x8[i] = mostCost, mostCost, mostCost
		}
	}

	// An intra macroblock is probable near other intra macroblocks.
	if done := mb.at - h.header.first; a.earlyStop && done > 4 {
		count := &h.stat.macroblocks
		a.fastIntra = !mb.typeLeft[0].intra() && !mb.typeTop.intra() && !mb.typeTopLeft.intra() && !mb.typeTopRight.intra() &&
			(h.header.kind != sliceP || !h.references[0][0].types[mb.at].intra()) &&
			done >= 3*(count[typeI4x4]+count[typeI8x8]+count[typeI16x16]+count[typeIPCM])
	}
	mb.skipMotion = false
	a.forceIntra = h.param.IntraRefresh && h.header.kind == sliceP && mb.x >= h.output.refreshStart && mb.x <= h.output.refreshEnd
	if a.forceIntra {
		a.fastIntra = false
		a.avoidTopRight = mb.x == h.output.refreshEnd
	}
}

// initVectorLimits calculates the limits for the vectors of a macroblock.
func (a *analysis[P]) initVectorLimits() {
	const border = 6 // The searches can go some steps out of the limits.
	h, mb := a.coder, &a.coder.mb
	limit := 4 * h.param.Analysis.VectorRange
	mb.vectorMin[0], mb.vectorMax[0] = 4*(-16*mb.x-24), 4*(16*(mb.width-mb.x-1)+24)
	mb.searchMin[0], mb.searchMax[0] = max(mb.vectorMin[0], -limit), min(mb.vectorMax[0], limit-1)
	if h.param.IntraRefresh && h.header.kind == sliceP {
		// The macroblocks before the column of the refresh must not use the samples after it.
		if most := (h.references[0][0].refreshEnd*16-3)*4 - 4*16*mb.x; most > 0 && mb.x < h.output.refreshStart {
			mb.searchMax[0] = min(mb.searchMax[0], most)
		}
	}
	mb.wholeMin[0], mb.wholeMax[0] = mb.searchMin[0]>>2+border, mb.searchMax[0]>>2-border

	pairs := toInt(h.param.Interlaced)
	if mb.x == 0 && mb.y&pairs == 0 {
		threadLimit := limit
		if h.frameThreads > 1 {
			row := (mb.y | pairs) * 16
			for list := toInt(h.header.kind == sliceB); list >= 0; list-- {
				for j := range h.referenceCounts[list] {
					done := h.references[list][j].origin.progress.wait(row + h.param.Analysis.VectorRangeThread)
					threadLimit = min(threadLimit, done-row)
				}
			}
			if h.param.Deterministic {
				threadLimit = h.param.Analysis.VectorRangeThread
			}
			threadLimit >>= pairs
			h.weighReferences(row + threadLimit)
			h.knownRows = (row + h.param.Analysis.VectorRangeThread) / 16
		}
		// The first two entries are for the frame macroblocks of a pair, and the last one is for field macroblocks.
		for i := range 3 {
			field := toInt(i == 2)
			y, height := mb.y>>field+toInt(i == 1), mb.height>>field
			mb.rowMin[i], mb.rowMax[i] = 4*(-16*y-24), 4*(16*(height-y-1)+24)
			mb.searchRowMin[i] = max(mb.rowMin[i], -limit)
			mb.searchRowMax[i] = min(mb.rowMax[i], limit-1, 4*threadLimit)
			mb.wholeRowMin[i], mb.wholeRowMax[i] = mb.searchRowMin[i]>>2+border, mb.searchRowMax[i]>>2-border
		}
	}
	i := pick(mb.interlaced, 2, mb.y&pairs)
	mb.vectorMin[1], mb.vectorMax[1] = mb.rowMin[i], mb.rowMax[i]
	mb.searchMin[1], mb.searchMax[1] = mb.searchRowMin[i], mb.searchRowMax[i]
	mb.wholeMin[1], mb.wholeMax[1] = mb.wholeRowMin[i], mb.wholeRowMax[i]
}

// initDetail prepares the data about the source for the decisions that keep detail.
//
// Parameters:
//   - small: the encoder will use blocks that are smaller than 8x8 pixels.
func (a *analysis[P]) initDetail(small bool) {
	mb, p := &a.coder.mb, &a.coder.param.Analysis
	if p.Trellis == 2 && mb.psyTrellis != 0 {
		a.initSourceTransform(p.Transform8x8)
	}
	if mb.psyRD == 0 {
		return
	}
	clear(mb.pic.haveTexture[:])
	if small {
		clear(mb.pic.haveSATD[:])
	}
}

// initSourceTransform calculates the coefficients of the source for the trellis.
//
// Parameters:
//   - both: calculate the coefficients for the two sizes of the transform. If it is false, the function calculates only the
//     coefficients for the size of the macroblock.
func (a *analysis[P]) initSourceTransform(both bool) {
	mb := &a.coder.mb
	if both || mb.largeTransform {
		for i := range mb.pic.sourceLarge {
			transform8(&mb.pic.sourceLarge[i], mb.source(0, sourceOffset[4*i]), a.black[:])
		}
	}
	if both || !mb.largeTransform {
		for i := range mb.pic.sourceSmall {
			transform4(&mb.pic.sourceSmall[i], mb.source(0, sourceOffset[i]), a.black[:])
		}
	}
}
