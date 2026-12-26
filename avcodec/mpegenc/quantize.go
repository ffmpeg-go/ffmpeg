// Quantizer of the MPEG video encoders
// Copyright (c) 2000, 2001 Fabrice Bellard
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

// Ported to Go from libavcodec/mpegvideo_enc.c and libavcodec/mpegvideo_unquantize.c in FFmpeg 9.1.

package mpegenc

import (
	"github.com/avsuite-go/ffmpeg/avcodec/blocks"
	"github.com/avsuite-go/ffmpeg/internal/kernel"
)

// block has the pixels or the coefficients of a square with eight rows.
type block = blocks.Block

// These are the scales of the numbers in the quantizer.
const (
	factorShift = 21 // The scale of the factors that replace a division.
	biasShift   = 8  // The scale of the bias.
	lambdaShift = 7  // The scale of the Lagrange factor.
	lambdaScale = 1 << lambdaShift
	qpToLambda  = 118 // Converts a quantizer to a Lagrange factor.
)

// maxLevel is the largest absolute coefficient that has a length in the tables of [runLengths], plus one.
const maxLevel = 64

// quantizer changes the pixels of a block to quantized coefficients.
//
// Parameters:
//   - s: the state of the slice.
//   - b: the pixels, or the differences. The function writes the coefficients.
//   - n: the number of the block in the macroblock. Numbers above 3 are chroma.
//   - qscale: the quantizer.
//
// It returns the position of the last coefficient in the scan, and whether a coefficient is too large for the format. If all
// coefficients are zero, the position is -1, or 0 for an intra block.
type quantizer func(s *slice, b *block, n, qscale int) (last int, overflow bool)

// unquantizeFunc changes quantized coefficients back to the values for the transform. The parameters are the same as for
// [quantizer]. The field lastIndex of the slice must have the position of the last coefficient.
type unquantizeFunc func(s *slice, b *block, n, qscale int)

// unquantizer has the functions for the two types of blocks.
type unquantizer struct{ intra, inter unquantizeFunc }

// scanOrder is an order of the coefficients.
type scanOrder struct {
	order [64]uint8 // The index in the block for each position in the scan.
	end   [64]uint8 // The largest index for this position and all positions before it.
	rank  [64]uint8 // The position in the scan plus one, for each index in the block.
}

// newScan makes an order.
//
// Parameters:
//   - order: the index in the block for each position.
func newScan(order [64]uint8) *scanOrder {
	s := &scanOrder{order: order}
	end := uint8(0)
	for i, j := range order {
		end = max(end, j)
		s.end[i] = end
		s.rank[j] = uint8(i + 1)
	}
	return s
}

// lengthTable has the number of bits for each run of zeros and each coefficient. The index is run*128 + level + 64.
type lengthTable [lengthCount]uint8

// lengthCount is the number of values in a [lengthTable].
const lengthCount = maxLevel * 2 * maxLevel

// runLengths has the tables for one type of block: for the last coefficient, and for the other coefficients.
type runLengths struct{ normal, last *lengthTable }

// bits returns the number of bits for a coefficient.
//
// Parameters:
//   - table: one of the tables.
//   - run: the number of zeros before the coefficient.
//   - level: the coefficient.
//   - escape: the result if the table does not have the coefficient.
func (*runLengths) bits(table *lengthTable, run, level, escape int) int {
	if uint(level+maxLevel) >= 2*maxLevel {
		return escape
	}
	return int(table[run*2*maxLevel+level+maxLevel])
}

// codeLengths has the lengths of the codes for the coefficients.
type codeLengths struct {
	intra, inter runLengths
	intraChroma  *runLengths // For the chroma of intra macroblocks. Nil if the lengths are the same as for the luma.
	lumaDC       *[512]uint8 // For the first coefficient of an intra block. The index is the coefficient plus 256.
	escape       int         // The length of a coefficient that is not in the tables.
}

// nonLinearScales has the second scale of the quantizer in MPEG-2.
var nonLinearScales = [32]int{
	0, 1, 2, 3, 4, 5, 6, 7, 8, 10, 12, 14, 16, 18, 20, 22, 24, 28, 32, 36, 40, 44, 48, 52, 56, 64, 72, 80, 88, 96, 104, 112,
}

// quantizerTables has the matrices and the values that the quantizer calculates from them.
type quantizerTables struct {
	intraMatrix, interMatrix   [64]uint16
	nonLinear                  bool          // Use the non-linear scale of MPEG-2.
	intraFactors, interFactors [32][64]int32 // The factor for each quantizer and coefficient.
	intraBias, interBias       int           // The value to add before the bits are removed, multiplied by 1<<biasShift.
	chroma                     *chromaTables // For the chroma of intra macroblocks. Nil if the matrix is the same as for the luma.
	scales                     [32]int       // Two times the quantizer, or the value of the non-linear scale.
	minLevel, maxLevel         int           // The limits of the coefficients.
}

// setFlatMatrices writes the matrices for a quantizer with the same step for all coefficients.
func (t *quantizerTables) setFlatMatrices() {
	for i := range t.intraMatrix {
		t.intraMatrix[i], t.interMatrix[i] = 16, 16
	}
}

// chromaTables has the matrix and the factors for the chroma.
type chromaTables struct {
	matrix  [64]uint16
	factors [32][64]int32
}

// prepare calculates the scales and the factors.
//
// Parameters:
//   - first: the smallest quantizer.
func (t *quantizerTables) prepare(first int) {
	for q := range t.scales {
		t.scales[q] = 2 * q
	}
	if t.nonLinear {
		t.scales = nonLinearScales
	}
	for q := first; q < len(t.scales); q++ {
		for i := range 64 {
			t.intraFactors[q][i] = quantizerFactor(t.scales[q], t.intraMatrix[i])
			t.interFactors[q][i] = quantizerFactor(t.scales[q], t.interMatrix[i])
		}
	}
}

// quantizerFactor returns the factor that replaces the division by the step of a coefficient.
//
// Parameters:
//   - scale: refer to [quantizerTables].
//   - value: the value in the matrix.
func quantizerFactor(scale int, value uint16) int32 {
	return int32((2 << factorShift) / (int64(scale) * int64(value)))
}

// denoiser decreases small coefficients. It measures the noise of each coefficient.
type denoiser struct {
	sums    [2][64]int32 // The sum of the absolute coefficients for inter and intra blocks.
	counts  [2]int       // The number of blocks.
	offsets *[2][64]int  // The value to subtract from each coefficient. It is nil if the noise reduction is off.
}

// apply decreases the coefficients of a block.
//
// Parameters:
//   - b: the coefficients.
//   - intra: true for an intra block.
func (d *denoiser) apply(b *block, intra bool) {
	if d.offsets == nil {
		return
	}
	kind := 0
	if intra {
		kind = 1
	}
	d.counts[kind]++
	for i, v := range b {
		size := absolute(int(v))
		d.sums[kind][i] += int32(size)
		size = max(size-d.offsets[kind][i], 0)
		if v < 0 {
			size = -size
		}
		b[i] = int16(size)
	}
}

// blockPlan has the values that the quantizers need for a block.
type blockPlan struct {
	first   int        // The first position in the scan that is not the mean value of an intra block.
	scan    *scanOrder // The order of the coefficients.
	factors *[64]int32 // The factors for the coefficients.
	matrix  *[64]uint16
	bias    int64
	lengths *runLengths
}

// begin transforms a block and quantizes the mean value of an intra block.
//
// Parameters: refer to [quantizer].
func (s *slice) begin(b *block, n, qscale int) blockPlan {
	blocks.Forward.Best(b)
	s.noise.apply(b, s.intra)
	if !s.intra {
		return blockPlan{
			scan: s.interScan, factors: &s.tables.interFactors[qscale], matrix: &s.tables.interMatrix,
			bias: int64(s.tables.interBias) << (factorShift - biasShift), lengths: &s.lengths.inter,
		}
	}
	scale := s.codedMeanScale(n) << 3
	b[0] = int16((int(b[0]) + scale>>1) / scale)
	plan := blockPlan{
		first: 1, scan: s.scan, factors: &s.tables.intraFactors[qscale], matrix: &s.tables.intraMatrix,
		bias: int64(s.tables.intraBias) << (factorShift - biasShift), lengths: s.intraLengths(n),
	}
	if chroma := s.tables.chroma; chroma != nil && n > 3 {
		plan.factors, plan.matrix = &chroma.factors[qscale], &chroma.matrix
	}
	return plan
}

// intraLengths returns the lengths of the codes for an intra block.
//
// Parameters:
//   - n: the number of the block.
func (s *slice) intraLengths(n int) *runLengths {
	if n > 3 && s.lengths.intraChroma != nil {
		return s.lengths.intraChroma
	}
	return &s.lengths.intra
}

// quantizeBlock is the usual [quantizer].
func quantizeBlock(s *slice, b *block, n, qscale int) (last int, overflow bool) {
	plan := s.begin(b, n, qscale)
	mean := b[0]
	if plan.first > 0 {
		b[0] = 0
	}
	rank, all := quantizeLevels.Best(b, plan.factors, plan.bias, &plan.scan.rank)
	if plan.first > 0 {
		b[0] = mean
	}
	return max(rank, plan.first) - 1, all > s.tables.maxLevel
}

// quantizeLevels quantizes the coefficients of a block.
var quantizeLevels = kernel.New(quantizeAll)

// quantizeAll is the plain version of [quantizeLevels].
//
// Parameters:
//   - b: the coefficients. The function writes the levels.
//   - factors, bias: refer to [blockPlan]. The bias must be less than 1<<factorShift, so that zeros do not change.
//   - ranks: refer to [scanOrder].
//
// It returns the largest rank of a level that is not zero, or 0 if all levels are zero. It also returns a number that has all
// bits of the absolute levels.
func quantizeAll(b *block, factors *[64]int32, bias int64, ranks *[64]uint8) (rank, all int) {
	for i, v := range b {
		level := max(quantizeLevel(v, factors[i], bias), 0)
		if level == 0 {
			b[i] = 0
			continue
		}
		rank = max(rank, int(ranks[i]))
		all |= int(level)
		if v < 0 {
			level = -level
		}
		b[i] = int16(level)
	}
	return rank, all
}

// quantizeLevel quantizes the absolute value of a coefficient. The result is zero or negative if the coefficient is too small.
//
// Parameters:
//   - v: the coefficient.
//   - factor, bias: refer to [blockPlan].
func quantizeLevel(v int16, factor int32, bias int64) int64 {
	level := int64(v) * int64(factor)
	return (max(level, -level) + bias) >> factorShift
}

// meanScale returns the scale of the mean value of an intra block.
//
// Parameters:
//   - n: the number of the block.
func (s *slice) meanScale(n int) int {
	if n < 4 {
		return s.lumaScale
	}
	return s.chromaScale
}

// codedMeanScale returns the scale that the quantizer uses for the mean value of an intra block.
//
// Parameters:
//   - n: the number of the block.
func (s *slice) codedMeanScale(n int) int {
	if s.advancedIntra {
		return 1 // The encoder divides the value after the prediction.
	}
	return s.meanScale(n)
}

// linearUnquantizer makes a function for the formats that multiply each coefficient by a value in a matrix.
//
// Parameters:
//   - intra: true for intra blocks.
//   - odd: true to make each value odd, as in MPEG-1.
//   - mismatch: true to change the last coefficient if the sum of the coefficients is even, as in MPEG-2.
func linearUnquantizer(intra, odd, mismatch bool) unquantizeFunc {
	return func(s *slice, b *block, n, qscale int) {
		scale, last := int32(s.tables.scales[qscale]), s.lastIndex[n]
		if !intra {
			parity := 0
			if last >= 0 {
				parity = scaleLevels.Best(b, &s.tables.interMatrix, scale, 1, int(s.scan.end[last]), odd)
			}
			if mismatch {
				b[63] ^= int16(parity ^ 1)
			}
			return
		}
		mean, parity := b[0]*int16(s.meanScale(n)), 0
		if last > 0 {
			b[0] = 0
			parity = scaleLevels.Best(b, &s.tables.intraMatrix, scale, 0, int(s.scan.end[last]), odd)
		}
		b[0] = mean
		if mismatch {
			b[63] ^= int16(parity ^ int(mean&1) ^ 1)
		}
	}
}

// These functions calculate coefficients from levels.
var (
	scaleLevels = kernel.New(scaleByMatrix)
	stepLevels  = kernel.New(unquantizeSteps)
)

// scaleByMatrix multiplies each level by a scale and by a value of a matrix. Levels that are zero do not change.
//
// Parameters:
//   - b: the levels. The function writes the coefficients.
//   - matrix: the matrix.
//   - scale: the scale.
//   - bias: the value that the function adds to two times the absolute level.
//   - last: the last index that can have a level. All levels after it must be zero.
//   - odd: true to make each value odd.
//
// It returns 1 if the sum of the coefficients is odd.
func scaleByMatrix(b *block, matrix *[64]uint16, scale, bias int32, last int, odd bool) (parity int) {
	for i, v := range b[:last+1] {
		if v == 0 {
			continue
		}
		level := (int32(absolute(int(v)))*2 + bias) * scale * int32(matrix[i]) >> 5
		if odd {
			level = (level - 1) | 1
		}
		parity ^= int(level & 1)
		if v < 0 {
			level = -level
		}
		b[i] = int16(level)
	}
	return parity
}

// These are the unquantizers of the formats.
var (
	unquantizeMPEG1 = unquantizer{intra: linearUnquantizer(true, true, false), inter: linearUnquantizer(false, true, false)}
	unquantizeMPEG2 = unquantizer{intra: linearUnquantizer(true, false, false), inter: linearUnquantizer(false, false, true)}
	// unquantizeExact makes the same pictures as the decoder. The other functions are faster in FFmpeg.
	unquantizeExact = unquantizer{intra: linearUnquantizer(true, false, true), inter: linearUnquantizer(false, false, true)}
	unquantizeH263  = unquantizer{intra: unquantizeH263Intra, inter: unquantizeH263Inter}
)

// unquantizeH263Intra is the [unquantizeFunc] of H.263 and MPEG-4 for intra blocks.
func unquantizeH263Intra(s *slice, b *block, n, qscale int) {
	b[0] *= int16(s.codedMeanScale(n))
	end := 63 // The prediction can add coefficients after the last one.
	if !s.acPrediction {
		end = int(s.scan.end[s.lastIndex[n]])
	}
	offset := (qscale - 1) | 1
	if s.advancedIntra {
		offset = 0
	}
	mean := b[0]
	b[0] = 0
	stepLevels.Best(b, end, qscale, offset)
	b[0] = mean
}

// unquantizeH263Inter is the [unquantizeFunc] of H.263 and MPEG-4 for inter blocks.
func unquantizeH263Inter(s *slice, b *block, n, qscale int) {
	if s.lastIndex[n] < 0 {
		return
	}
	stepLevels.Best(b, int(s.interScan.end[s.lastIndex[n]]), qscale, (qscale-1)|1)
}

// unquantizeSteps multiplies the coefficients by two times the quantizer and moves them away from zero.
//
// Parameters:
//   - b: the coefficients.
//   - last: the last index that can have a coefficient. All coefficients after it must be zero.
//   - qscale: the quantizer.
//   - distance: the distance to move.
func unquantizeSteps(b *block, last, qscale, distance int) {
	multiplier, offset := int16(qscale*2), int16(distance)
	for i, v := range b[:last+1] {
		if v > 0 {
			b[i] = v*multiplier + offset
		} else if v < 0 {
			b[i] = v*multiplier - offset
		}
	}
}

// limitLevels limits the coefficients of a block to the range of the format.
//
// Parameters:
//   - b: the block.
//   - last: the position of the last coefficient in the scan.
//
// It returns the number of coefficients that it changed.
func (s *slice) limitLevels(b *block, last int) (changed int) {
	first := 0
	if s.intra {
		first = 1 // The mean value has a different range.
	}
	for i := first; i <= last; i++ {
		v := &b[s.scan.order[i]]
		if limited := min(max(int(*v), s.tables.minLevel), s.tables.maxLevel); limited != int(*v) {
			*v = int16(limited)
			changed++
		}
	}
	return changed
}
