// deinterlacing with vectors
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

// Ported to Go from libavfilter/vf_yadif.c, libavfilter/bwdifdsp.c and libavfilter/vf_w3fdif.c in FFmpeg 9.1.

//go:build goexperiment.simd && (amd64 || arm64)

package picture

import "github.com/avsuite-go/ffmpeg/internal/vec"

func init() {
	supported := vec.HasAVX2()
	yadifMiddle.Add(vec.NameAVX2, yadifMiddleAVX2, supported)
	bwdifMiddle.Add(vec.NameAVX2, bwdifMiddleAVX2, supported)
	westonRows.Add(vec.NameAVX2, westonRowAVX2, supported)
}

// blockSize is the number of values in a vector.
const blockSize = 16

// words is a vector of values.
type words = vec.Int16x16

// loadWords reads 16 values. The values must be smaller than 32768.
//
// Parameters:
//   - row: the row.
//   - x: the position of the first value.
func loadWords(row []uint16, x int) words { return vec.LoadUint16x16(row[x:]).AsInt16x16() }

// boundsAVX2 is [fieldRows.bounds] with vectors.
//
// Parameters:
//   - x: the position in the rows.
//   - above, below: the values in the rows above and below.
func (r *fieldRows) boundsAVX2(x int, above, below words) (middle, change, difference words) {
	first, second := loadWords(r.same[0][2], x), loadWords(r.same[1][2], x)
	change = first.Sub(second).Abs()
	before := loadWords(r.above[0], x).Sub(above).Abs().Add(loadWords(r.below[0], x).Sub(below).Abs())
	after := loadWords(r.above[2], x).Sub(above).Abs().Add(loadWords(r.below[2], x).Sub(below).Abs())
	return first.Add(second).ShiftAllRight(1), change, change.Max(before).Max(after).ShiftAllRight(1)
}

// checkSpatialAVX2 is [bounds.checkSpatial] with vectors. The result is the new difference.
//
// Parameters:
//   - x: the position in the rows.
//   - above, below: the values in the rows above and below.
//   - middle, difference: the results of boundsAVX2.
func (r *fieldRows) checkSpatialAVX2(x int, above, below, middle, difference words) words {
	overAbove := loadWords(r.same[0][1], x).Add(loadWords(r.same[1][1], x)).ShiftAllRight(1).Sub(above)
	underBelow := loadWords(r.same[0][3], x).Add(loadWords(r.same[1][3], x)).ShiftAllRight(1).Sub(below)
	toAbove, toBelow := middle.Sub(above), middle.Sub(below)
	high := toBelow.Max(toAbove).Max(overAbove.Min(underBelow))
	low := toBelow.Min(toAbove).Min(overAbove.Max(underBelow))
	return difference.Max(low).Max(words{}.Sub(high))
}

// edgeScoreAVX2 is [edgeScore] with vectors.
//
// Parameters: refer to edgeScore.
func edgeScoreAVX2(above, below []uint16, x, shift int) words {
	left := loadWords(above, x+shift-1).Sub(loadWords(below, x-shift-1)).Abs()
	center := loadWords(above, x+shift).Sub(loadWords(below, x-shift)).Abs()
	right := loadWords(above, x+shift+1).Sub(loadWords(below, x-shift+1)).Abs()
	return left.Add(center).Add(right)
}

// yadifMiddleAVX2 is [yadifMiddlePlain] with vectors.
//
// Parameters: refer to [spanFilter].
func yadifMiddleAVX2(dst []uint16, r *fieldRows, first, last int, spatial bool) {
	aboveRow, belowRow := r.above[1], r.below[1]
	if last-first < blockSize {
		yadifMiddlePlain(dst, r, first, last, spatial)
		return
	}
	// The last two blocks can have some of the same values.
	for x := first; x < last; x += blockSize {
		x = min(x, last-blockSize)
		above, below := loadWords(r.above[1], x), loadWords(r.below[1], x)
		middle, _, difference := r.boundsAVX2(x, above, below)
		best := edgeScoreAVX2(aboveRow, belowRow, x, 0).Sub(vec.BroadcastInt16x16(1))
		prediction := above.Add(below).ShiftAllRight(1)
		for sign := -1; sign <= 1; sign += 2 {
			near := edgeScoreAVX2(aboveRow, belowRow, x, sign)
			better := best.Greater(near)
			best = near.IfElse(better, best)
			mean := loadWords(aboveRow, x+sign).Add(loadWords(belowRow, x-sign)).ShiftAllRight(1)
			prediction = mean.IfElse(better, prediction)

			far := edgeScoreAVX2(aboveRow, belowRow, x, 2*sign)
			better = best.Greater(far).And(better)
			best = far.IfElse(better, best)
			mean = loadWords(aboveRow, x+2*sign).Add(loadWords(belowRow, x-2*sign)).ShiftAllRight(1)
			prediction = mean.IfElse(better, prediction)
		}
		if spatial {
			difference = r.checkSpatialAVX2(x, above, below, middle, difference)
		}
		prediction.Min(middle.Add(difference)).Max(middle.Sub(difference)).AsUint16x16().Store(dst[x:])
	}
	vec.ClearUpperHalves()
}

// pairs multiplies the values of two vectors with two factors and adds the products. The two results have the order that
// the function SaturateToInt16ConcatGrouped needs.
//
// Parameters:
//   - a, b: the values.
//   - factorA, factorB: the factors.
func pairs(a, b words, factorA, factorB int16) (low, high vec.Int32x8) {
	factors := vec.BroadcastInt32x8(int32(factorB)<<16 | int32(uint16(factorA))).AsInt16x16()
	return a.InterleaveLoGrouped(b).DotProductPairs(factors), a.InterleaveHiGrouped(b).DotProductPairs(factors)
}

// sumOfFields returns the sum of the values that are in the rows with the same number in the two other fields.
//
// Parameters:
//   - i: the number of the row. The row 2 has the distance 0, and the rows 0 and 4 have the distance 4.
//   - x: the position in the row.
func (r *fieldRows) sumOfFields(i, x int) words {
	return loadWords(r.same[0][i], x).Add(loadWords(r.same[1][i], x))
}

// bwdifMiddleAVX2 is [bwdifMiddlePlain] with vectors.
//
// Parameters: refer to [spanFilter].
func bwdifMiddleAVX2(dst []uint16, r *fieldRows, first, last int, spatial bool) {
	limit := vec.BroadcastInt16x16(int16(r.limit))
	if last-first < blockSize {
		bwdifMiddlePlain(dst, r, first, last, spatial)
		return
	}
	// The last two blocks can have some of the same values.
	for x := first; x < last; x += blockSize {
		x = min(x, last-blockSize)
		above, below := loadWords(r.above[1], x), loadWords(r.below[1], x)
		middle, change, difference := r.boundsAVX2(x, above, below)
		still := difference.Equal(words{})
		difference = r.checkSpatialAVX2(x, above, below, middle, difference)
		near, far := above.Add(below), loadWords(r.farAbove, x).Add(loadWords(r.farBelow, x))

		sum0 := r.sumOfFields(2, x)
		sum2, sum4 := r.sumOfFields(1, x).Add(r.sumOfFields(3, x)), r.sumOfFields(0, x).Add(r.sumOfFields(4, x))
		low, high := pairs(sum0, sum2, bwdifHigh0, -bwdifHigh1)
		moreLow, moreHigh := pairs(sum4, words{}, bwdifHigh2, 0)
		currentLow, currentHigh := pairs(near, far, bwdifLow0, -bwdifLow1)
		low = low.Add(moreLow).ShiftAllRight(2).Add(currentLow).ShiftAllRight(13)
		high = high.Add(moreHigh).ShiftAllRight(2).Add(currentHigh).ShiftAllRight(13)
		moving := low.SaturateToInt16ConcatGrouped(high)

		low, high = pairs(near, far, bwdifSpatial0, -bwdifSpatial1)
		alone := low.ShiftAllRight(13).SaturateToInt16ConcatGrouped(high.ShiftAllRight(13))

		v := moving.IfElse(above.Sub(below).Abs().Greater(change), alone)
		v = v.Min(middle.Add(difference)).Max(middle.Sub(difference)).Max(words{}).Min(limit)
		middle.IfElse(still, v).AsUint16x16().Store(dst[x:])
	}
	vec.ClearUpperHalves()
}

// westonRowAVX2 is [westonRowPlain] with vectors.
//
// Parameters: refer to [westonRow].
func westonRowAVX2(dst []uint16, r *fieldRows, f weston) {
	if len(dst) < blockSize {
		westonRowPlain(dst, r, f)
		return
	}
	limit := vec.BroadcastInt16x16(int16(r.limit))
	// The last two blocks can have some of the same values.
	for x := 0; x < len(dst); x += blockSize {
		x = min(x, len(dst)-blockSize)
		near, far := loadWords(r.above[1], x).Add(loadWords(r.below[1], x)), loadWords(r.farAbove, x).Add(loadWords(r.farBelow, x))
		sum0 := r.sumOfFields(2, x)
		sum2, sum4 := r.sumOfFields(1, x).Add(r.sumOfFields(3, x)), r.sumOfFields(0, x).Add(r.sumOfFields(4, x))
		low, high := pairs(near, far, int16(f.near), int16(f.far))
		more, moreHigh := pairs(sum0, sum2, int16(f.high[0]), int16(f.high[1]))
		last, lastHigh := pairs(sum4, words{}, int16(f.high[2]), 0)
		low, high = low.Add(more).Add(last).ShiftAllRight(15), high.Add(moreHigh).Add(lastHigh).ShiftAllRight(15)
		low.SaturateToInt16ConcatGrouped(high).Max(words{}).Min(limit).AsUint16x16().Store(dst[x:])
	}
	vec.ClearUpperHalves()
}
