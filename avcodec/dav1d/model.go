// dav1d, adaptive probabilities
// Copyright © 2018-2021, VideoLAN and dav1d authors
// Copyright © 2018, Two Orioles, LLC
// Copyright © 2018, VideoLAN and dav1d authors
// The file COPYING has the licence.

// Ported to Go from src/cdf.c and src/cdf.h in dav1d 1.6.0.

package dav1d

import "unsafe"

// Each list of probabilities is for one symbol. It contains 32768 minus the cumulative probabilities. The number of the decoded
// symbols comes after these values. It controls the speed of the adaptation.

// coefficientModel has the probabilities for the coefficients.
type coefficientModel struct {
	ends16      [2][2][8]uint16 // The number of coefficients in a block of 16 coefficients.
	ends32      [2][2][8]uint16
	ends64      [2][2][8]uint16
	ends128     [2][2][8]uint16
	ends256     [2][2][16]uint16
	ends512     [2][16]uint16
	ends1024    [2][16]uint16
	lastTokens  [2*squareSizes - 1][4][4]uint16
	tokens      [2*squareSizes - 1][26][4]uint16
	lineTokens  [2 * size32x32][15][4]uint16
	largeTokens [4][2][21][4]uint16
	endBits     [2*squareSizes - 1][9][2]uint16
	isZero      [squareSizes][13][2]uint16
}

// commonModel has the probabilities for the elements in all blocks.
type commonModel struct {
	chromaModes      [2][intraModes][chromaModes + 2]uint16
	partitions       [blockLevels][4][partitions + 6]uint16
	lumaFactors      [6][16]uint16
	interTypes16     [2][16]uint16
	interTypes12     [16]uint16
	intraTypes7      [2][intraModes][8]uint16
	intraTypes5      [3][intraModes][8]uint16
	lumaSigns        [8]uint16
	angles           [8][8]uint16
	recursiveModes   [8]uint16
	segments         [3][maxSegments]uint16
	paletteSizes     [2][7][8]uint16
	paletteIndexes   [2][7][5][8]uint16
	transformSizes   [squareSizes - 1][3][4]uint16
	quantizerChanges [4]uint16
	filterChanges    [5][4]uint16
	restorations     [4]uint16
	usesWiener       [2]uint16
	usesGuided       [2]uint16
	interTypes2      [4][2]uint16
	isRecursive      [blockSizes - block32x32][2]uint16
	transformSplits  [7][3][2]uint16
	skips            [3][2]uint16
	hasLumaPalette   [7][3][2]uint16
	hasChromaPalette [2][2]uint16
	meanSigns        [2][3][2]uint16
}

// intraModel has the probabilities for the elements that are only in frames without motion. Their values are always the initial
// values at the start of a tile.
type intraModel struct {
	copiesFrame [2]uint16
	keyModes    [5][5][intraModes + 3]uint16
}

// interModel has the probabilities for the elements that are only in frames with motion.
type interModel struct {
	lumaModes         [4][intraModes + 3]uint16
	wedges            [9][16]uint16
	pairModes         [8][pairModes]uint16
	filters           [2][8][4]uint16
	interIntraModes   [3][4]uint16
	motions           [block8x4][4]uint16
	skipModes         [3][2]uint16
	isNotNew          [6][2]uint16
	isNotGlobal       [2][2]uint16
	isNotNearest      [6][2]uint16
	isLater           [3][2]uint16
	isInter           [4][2]uint16
	isPair            [5][2]uint16
	isTwoWay          [5][2]uint16
	isAverage         [6][2]uint16
	isMasked          [6][2]uint16
	isSegmented       [9][2]uint16
	references        [6][3][2]uint16
	forward           [3][3][2]uint16
	backward          [2][3][2]uint16
	oneWay            [3][3][2]uint16
	isPredicted       [3][2]uint16
	isInterIntra      [3][2]uint16
	isInterIntraWedge [7][2]uint16
	isOverlapped      [block8x4][2]uint16
	joints            [4]uint16
}

// vectorModel has the probabilities for one component of the difference of a vector.
type vectorModel struct {
	classes        [16]uint16
	sign           [2]uint16
	smallBit       [2]uint16
	smallFractions [2][4]uint16
	smallEighth    [2]uint16
	bits           [10][2]uint16
	fractions      [4]uint16
	eighth         [2]uint16
}

// model has all probabilities.
type model struct {
	coefficients coefficientModel
	modes        commonModel
	intra        intraModel
	inter        interModel
	vectors      [2]vectorModel // For the vertical and the horizontal component.
}

// newModel makes a model with the initial values.
//
// Parameters:
//   - quantizer: the index of the quantizer for the coefficients of the luma samples.
func newModel(quantizer int) *model {
	level := number(quantizer > 20) + number(quantizer > 60) + number(quantizer > 120)
	return &model{defaultCoefficients[level], defaultModes, defaultIntra, defaultInter, [2]vectorModel{defaultVectors, defaultVectors}}
}

// resetCounts sets the numbers of the decoded symbols to zero.
//
// Parameters:
//   - lists: an array that contains lists of probabilities. It can have more than one dimension.
//   - size: the length of one list.
//   - count: the index of the number in a list.
func resetCounts[T any](lists *T, size, count int) {
	values := unsafe.Slice((*uint16)(unsafe.Pointer(lists)), int(unsafe.Sizeof(*lists))/2)
	for i := count; i < len(values); i += size {
		values[i] = 0
	}
}

// update replaces the probabilities by those at the end of a tile. It sets the numbers of the decoded symbols to zero.
//
// Parameters:
//   - from: the probabilities at the end of the tile.
//   - inter: true if the frame can have motion.
func (m *model) update(from *model, inter bool) {
	m.coefficients, m.modes = from.coefficients, from.modes
	c := &m.coefficients
	resetCounts(&c.ends16, 8, 4)
	resetCounts(&c.ends32, 8, 5)
	resetCounts(&c.ends64, 8, 6)
	resetCounts(&c.ends128, 8, 7)
	resetCounts(&c.ends256, 16, 8)
	resetCounts(&c.ends512, 16, 9)
	resetCounts(&c.ends1024, 16, 10)
	resetCounts(&c.lastTokens, 4, 2)
	resetCounts(&c.tokens, 4, 3)
	resetCounts(&c.lineTokens, 4, 3)
	resetCounts(&c.largeTokens, 4, 3)
	resetCounts(&c.endBits, 2, 1)
	resetCounts(&c.isZero, 2, 1)

	b := &m.modes
	resetCounts(&b.chromaModes[0], chromaModes+2, chromaModes-2)
	resetCounts(&b.chromaModes[1], chromaModes+2, chromaModes-1)
	for level := range b.partitions {
		resetCounts(&b.partitions[level], partitions+6, int(partitionCounts[level]))
	}
	resetCounts(&b.lumaFactors, 16, 15)
	resetCounts(&b.interTypes16, 16, 15)
	resetCounts(&b.interTypes12, 16, 11)
	resetCounts(&b.intraTypes7, 8, 6)
	resetCounts(&b.intraTypes5, 8, 4)
	resetCounts(&b.lumaSigns, 8, 7)
	resetCounts(&b.angles, 8, 6)
	resetCounts(&b.recursiveModes, 8, 4)
	resetCounts(&b.segments, maxSegments, maxSegments-1)
	resetCounts(&b.paletteSizes, 8, 6)
	for plane := range b.paletteIndexes {
		for size := range b.paletteIndexes[plane] {
			resetCounts(&b.paletteIndexes[plane][size], 8, size+1)
		}
	}
	for size := range b.transformSizes {
		resetCounts(&b.transformSizes[size], 4, min(size+1, 2))
	}
	resetCounts(&b.quantizerChanges, 4, 3)
	resetCounts(&b.filterChanges, 4, 3)
	resetCounts(&b.restorations, 4, 2)
	resetCounts(&b.usesWiener, 2, 1)
	resetCounts(&b.usesGuided, 2, 1)
	resetCounts(&b.interTypes2, 2, 1)
	resetCounts(&b.isRecursive, 2, 1)
	resetCounts(&b.transformSplits, 2, 1)
	resetCounts(&b.skips, 2, 1)
	resetCounts(&b.hasLumaPalette, 2, 1)
	resetCounts(&b.hasChromaPalette, 2, 1)
	resetCounts(&b.meanSigns, 2, 1)

	if !inter {
		return
	}
	m.inter, m.vectors = from.inter, from.vectors
	i := &m.inter
	resetCounts(&i.lumaModes, intraModes+3, intraModes-1)
	resetCounts(&i.wedges, 16, 15)
	resetCounts(&i.pairModes, pairModes, pairModes-1)
	resetCounts(&i.filters, 4, 2)
	resetCounts(&i.interIntraModes, 4, 3)
	resetCounts(&i.motions, 4, 2)
	resetCounts(&i.skipModes, 2, 1)
	resetCounts(&i.isNotNew, 2, 1)
	resetCounts(&i.isNotGlobal, 2, 1)
	resetCounts(&i.isNotNearest, 2, 1)
	resetCounts(&i.isLater, 2, 1)
	resetCounts(&i.isInter, 2, 1)
	resetCounts(&i.isPair, 2, 1)
	resetCounts(&i.isTwoWay, 2, 1)
	resetCounts(&i.isAverage, 2, 1)
	resetCounts(&i.isMasked, 2, 1)
	resetCounts(&i.isSegmented, 2, 1)
	resetCounts(&i.references, 2, 1)
	resetCounts(&i.forward, 2, 1)
	resetCounts(&i.backward, 2, 1)
	resetCounts(&i.oneWay, 2, 1)
	resetCounts(&i.isPredicted, 2, 1)
	resetCounts(&i.isInterIntra, 2, 1)
	resetCounts(&i.isInterIntraWedge, 2, 1)
	resetCounts(&i.isOverlapped, 2, 1)
	resetCounts(&i.joints, 4, 3)
	for component := range m.vectors {
		v := &m.vectors[component]
		resetCounts(&v.classes, 16, 10)
		resetCounts(&v.sign, 2, 1)
		resetCounts(&v.smallBit, 2, 1)
		resetCounts(&v.smallFractions, 4, 3)
		resetCounts(&v.smallEighth, 2, 1)
		resetCounts(&v.bits, 2, 1)
		resetCounts(&v.fractions, 4, 3)
		resetCounts(&v.eighth, 2, 1)
	}
}
