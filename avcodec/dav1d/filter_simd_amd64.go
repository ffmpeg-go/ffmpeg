// dav1d, directional filter and restoration filters with vectors
// Copyright © 2018, VideoLAN and dav1d authors
// Copyright © 2018, Two Orioles, LLC
// The file COPYING has the licence.

// Ported to Go from src/cdef_tmpl.c and src/looprestoration_tmpl.c in dav1d 1.6.0.

//go:build goexperiment.simd

package dav1d

import (
	"encoding/binary"
	"simd/archsimd"
	"unsafe"

	"github.com/avsuite-go/ffmpeg/internal/pixels"
)

// The size of the memory for the direction search. The samples of a row start at searchMargin, and the other values are zero.
const (
	searchMargin = 16
	searchWidth  = searchMargin + 8 + 16
)

// directionSearch describes how to find the cost of a direction. The function moves each row to the right by a number of values, adds
// the rows, and then adds the weighted squares of the sums.
type directionSearch struct {
	cost      int
	usesPairs bool   // The values of a row are the sums of two samples.
	shifts    [8]int // The movement of each row.
	weights   *[16]int32
}

// The weights are 840 divided by the number of samples in a line.
var (
	straightWeights = [16]int32{105, 105, 105, 105, 105, 105, 105, 105}
	diagonalWeights = [16]int32{840, 420, 280, 210, 168, 140, 120, 105, 120, 140, 168, 210, 280, 420, 840}
	steepWeights    = [16]int32{420, 210, 140, 105, 105, 105, 105, 105, 140, 210, 420}
)

// directionSearches has the directions, except for the horizontal direction.
var directionSearches = [7]directionSearch{
	{cost: 0, shifts: [8]int{0, 1, 2, 3, 4, 5, 6, 7}, weights: &diagonalWeights},
	{cost: 1, usesPairs: true, shifts: [8]int{0, 1, 2, 3, 4, 5, 6, 7}, weights: &steepWeights},
	{cost: 3, usesPairs: true, shifts: [8]int{7, 6, 5, 4, 3, 2, 1, 0}, weights: &steepWeights},
	{cost: 4, shifts: [8]int{7, 6, 5, 4, 3, 2, 1, 0}, weights: &diagonalWeights},
	{cost: 5, shifts: [8]int{3, 3, 2, 2, 1, 1, 0, 0}, weights: &steepWeights},
	{cost: 6, weights: &straightWeights},
	{cost: 7, shifts: [8]int{0, 0, 1, 1, 2, 2, 3, 3}, weights: &steepWeights},
}

// findDirectionAVX2 is [findDirection] with vectors.
//
// Parameters: refer to findDirection.
func findDirectionAVX2(src []int16, stride int, extra uint) (direction int, variance uint32) {
	var rows [2][8][searchWidth]int16 // The samples, and the sums of two samples.
	var costs [8]uint32
	middle, one := archsimd.BroadcastInt16x8(128), archsimd.BroadcastInt16x8(1)
	for y := range 8 {
		v := archsimd.LoadInt16x8(src[y*stride:]).ShiftAllRight(uint64(extra)).Sub(middle)
		v.Store(rows[0][y][searchMargin:])
		pairs := v.DotProductPairs(one).SaturateToInt16Concat(archsimd.Int32x4{})
		pairs.Store(rows[1][y][searchMargin:])
		halves := pairs.DotProductPairs(one)
		sum := halves.GetElem(0) + halves.GetElem(1)
		costs[2] += uint32(sum * sum * 105)
	}
	for i := range directionSearches {
		s := &directionSearches[i]
		from := &rows[number(s.usesPairs)]
		var sum archsimd.Int16x16
		for y, shift := range s.shifts[:] {
			sum = sum.Add(archsimd.LoadInt16x16(from[y][searchMargin-shift:]))
		}
		low, high := sum.GetLo().ExtendToInt32(), sum.GetHi().ExtendToInt32()
		low = low.Mul(low).Mul(archsimd.LoadInt32x8(s.weights[:]))
		low = low.Add(high.Mul(high).Mul(archsimd.LoadInt32x8(s.weights[8:])))
		part := low.GetLo().Add(low.GetHi())
		part = part.ConcatAddPairs(part)
		costs[s.cost] = uint32(part.GetElem(0) + part.GetElem(1))
	}
	archsimd.ClearAVXUpperBits()
	return largestCost(&costs)
}

// alongTap is a pair of samples of the directional filter.
type alongTap struct {
	step                    int
	strength, scale, weight int16
}

// filterAlongAVX2 is [filterAlong] with vectors. A vector has two rows of the block.
//
// Parameters: refer to filterAlong.
func filterAlongAVX2[P sample](b *directionalBlock[P]) {
	var list [12]alongTap
	taps := list[:0]
	// add puts a tap in the list. The scale replaces a shift to the right, which is slow if the number of bits is not constant.
	add := func(step int, weight, strength int32) {
		taps = append(taps, alongTap{step, int16(strength), int16(uint16(1) << (15 - b.shiftFor(strength))), int16(weight)})
	}
	for k, weight := range b.tapsAlong() {
		if b.primary != 0 {
			add(b.steps[2][k], weight, b.primary)
			add(-b.steps[2][k], weight, b.primary)
		}
		if b.secondary != 0 {
			for _, i := range [2]int{0, 4} {
				add(b.steps[i][k], int32(2-k), b.secondary)
				add(-b.steps[i][k], int32(2-k), b.secondary)
			}
		}
	}
	round := archsimd.BroadcastInt16x16(8)
	for y := 0; y < b.height; y += 2 {
		at := b.start + y*b.sourceStride
		upper, lower := b.src[at:], b.src[at+b.sourceStride:]
		v := archsimd.Int16x16{}.SetLo(archsimd.LoadInt16x8(upper)).SetHi(archsimd.LoadInt16x8(lower))
		low, high := v.ToBits(), v
		var sum archsimd.Int16x16
		for i := range taps {
			t := &taps[i]
			upper, lower := b.src[at+t.step:], b.src[at+t.step+b.sourceStride:]
			other := archsimd.Int16x16{}.SetLo(archsimd.LoadInt16x8(upper)).SetHi(archsimd.LoadInt16x8(lower))
			low, high = low.Min(other.ToBits()), high.Max(other)
			difference := other.Sub(v)
			size := difference.Abs().ToBits()
			reduction := size.AddSaturated(size).MulHigh(archsimd.BroadcastUint16x16(uint16(t.scale)))
			size = size.Min(archsimd.BroadcastUint16x16(uint16(t.strength)).SubSaturated(reduction))
			sum = sum.Add(size.BitsToInt16().MulSign(difference).Mul(archsimd.BroadcastInt16x16(t.weight)))
		}
		sum = sum.Add(sum.ShiftAllRight(15)).Add(round).ShiftAllRight(4)
		storeTwoRows(b.dst[y*b.stride:], b.stride, v.Add(sum).Max(low.BitsToInt16()).Min(high), b.width)
	}
	archsimd.ClearAVXUpperBits()
}

// storeTwoRows writes the halves of a vector to two rows.
//
// Parameters:
//   - dst: the first row.
//   - stride: the distance between the two rows.
//   - v: the samples.
//   - width: the number of samples in a row: 4 or 8.
func storeTwoRows[P sample](dst []P, stride int, v archsimd.Int16x16, width int) {
	first, second := v.GetLo().AsUint64x2(), v.GetHi().AsUint64x2()
	if isByte[P]() {
		bytes := pixels.ToBytes(v.ToBits()).AsUint64x2()
		dst := sameMemory[uint8](dst)
		if width == 8 {
			binary.LittleEndian.PutUint64(dst, bytes.GetElem(0))
			binary.LittleEndian.PutUint64(dst[stride:], bytes.GetElem(1))
		} else {
			binary.LittleEndian.PutUint32(dst, uint32(bytes.GetElem(0)))
			binary.LittleEndian.PutUint32(dst[stride:], uint32(bytes.GetElem(1)))
		}
		return
	}
	words := sameMemory[uint16](dst)
	if width == 8 {
		first.AsUint16x8().Store(words)
		second.AsUint16x8().Store(words[stride:])
	} else {
		*(*uint64)(unsafe.Pointer(&words[:4][0])) = first.GetElem(0)
		*(*uint64)(unsafe.Pointer(&words[stride:][:4][0])) = second.GetElem(0)
	}
}

// symmetricFilter is a filter with 7 taps where the taps 4, 5 and 6 are equal to the taps 2, 1 and 0. The result is
// (sum + round) >> shift, with limits, minus the middle value.
type symmetricFilter struct {
	outer, inner            archsimd.Int16x16 // The taps 0 and 1, and the taps 2 and 3.
	round                   archsimd.Int32x8
	shift                   archsimd.Uint32x8
	smallest, largest, half archsimd.Int16x16
}

// newSymmetricFilter prepares the vectors.
//
// Parameters:
//   - taps: the taps 0, 1 and 2. The sum of all taps is 128.
//   - round, shift: the numbers for the result.
//   - most: the largest result. The smallest result is 0.
//   - half: the middle value.
func newSymmetricFilter(taps *[3]int8, round int32, shift uint, most, half int32) symmetricFilter {
	a, b, c := int16(taps[0]), int16(taps[1]), int16(taps[2])
	return symmetricFilter{
		outer: archsimd.BroadcastInt32x8(pixels.JoinFactors(a, b)).AsInt16x16(),
		inner: archsimd.BroadcastInt32x8(pixels.JoinFactors(c, 128-2*(a+b+c))).AsInt16x16(),
		round: archsimd.BroadcastInt32x8(round), shift: archsimd.BroadcastUint32x8(uint32(shift)),
		largest: archsimd.BroadcastInt16x16(int16(most)), half: archsimd.BroadcastInt16x16(int16(half)),
	}
}

// apply filters a row. The sum of two values must have a maximum of 16 bits.
//
// Parameters:
//   - dst: the output. The function writes complete vectors.
//   - src: the values, from the first one that the filter uses.
//   - step: the distance between two values for the filter.
//   - width: the number of results.
func (f *symmetricFilter) apply(dst, src []int16, step, width int) {
	for x := 0; x < width; x += 16 {
		at := src[x:]
		a := archsimd.LoadInt16x16(at).Add(archsimd.LoadInt16x16(at[6*step:]))
		b := archsimd.LoadInt16x16(at[step:]).Add(archsimd.LoadInt16x16(at[5*step:]))
		low := a.InterleaveLoGrouped(b).DotProductPairs(f.outer).Add(f.round)
		high := a.InterleaveHiGrouped(b).DotProductPairs(f.outer).Add(f.round)
		a = archsimd.LoadInt16x16(at[2*step:]).Add(archsimd.LoadInt16x16(at[4*step:]))
		b = archsimd.LoadInt16x16(at[3*step:])
		low = low.Add(a.InterleaveLoGrouped(b).DotProductPairs(f.inner))
		high = high.Add(a.InterleaveHiGrouped(b).DotProductPairs(f.inner))
		v := low.ShiftRight(f.shift).SaturateToInt16ConcatGrouped(high.ShiftRight(f.shift))
		v.Max(f.smallest).Min(f.largest).Sub(f.half).Store(dst[x:])
	}
}

// wienerAVX2 is [wiener] with vectors.
//
// Parameters: refer to wiener.
func wienerAVX2[P sample](r *restorer, b *restorationBlock[P]) {
	first, second := uint(3), uint(11)
	if b.depth == 12 {
		first, second = 5, 9
	}
	// The values between the two filters have a maximum of 15 bits. Without the middle value, the sum of two values has 16 bits.
	const half = 1 << 14
	across := newSymmetricFilter(&b.unit.horizontal, 1<<(b.depth+6)+1<<first>>1, first, 1<<(b.depth+8-first)-1, half)
	down := newSymmetricFilter(&b.unit.vertical, 1<<second>>1-1<<(b.depth+second-1)+half*128, second, b.most, 0)
	for y := range b.height + 6 {
		across.apply(r.rows[y*unitStride:], b.src[y*b.sourceStride:], 1, b.width)
	}
	for y := range b.height {
		down.apply(r.line[:], r.rows[y*unitStride:], unitStride, b.width)
		storeRows(b.dst[y*b.stride:], 0, r.line[:], 0, b.width, 1, b.most)
	}
	archsimd.ClearAVXUpperBits()
}

// findBoxesAVX2 is [findBoxes] with vectors.
//
// Parameters: refer to findBoxes.
func findBoxesAVX2[P sample](r *restorer, b *restorationBlock[P], to *boxes, radius int, strength uint32) {
	width := b.width + 2
	for y := 2 - radius; y < b.height+4+radius; y++ {
		src, sums := b.src[y*b.sourceStride+2-radius:], &r.sums[y]
		for x := 0; x < width; x += 8 {
			var sum, squares archsimd.Int32x8
			for i := range 2*radius + 1 {
				v := archsimd.LoadInt16x8(src[x+i:]).ExtendToInt32()
				sum, squares = sum.Add(v), squares.Add(v.AsInt16x16().DotProductPairs(v.AsInt16x16()))
			}
			sum.Store(sums[0][x:])
			squares.Store(sums[1][x:])
		}
	}
	count, inverse := uint32(9), uint32(455)
	if radius == 2 {
		count, inverse = 25, 164
	}
	extra := uint32(b.depth - 8)
	all := archsimd.BroadcastUint32x8
	counts, inverses, strengths := all(count), all(inverse), all(strength)
	shift, round, squareShift, squareRound := all(extra), all(1<<extra>>1), all(2*extra), all(1<<(2*extra)>>1)
	varianceRound, last, constantRound := all(1<<19), all(255), all(1<<11)
	one, dividend, half := archsimd.BroadcastFloat32x8(1), archsimd.BroadcastFloat32x8(256), archsimd.BroadcastFloat32x8(0.5)
	for y := 0; y < b.height+2; y += radius {
		rows := r.sums[y+2-radius:][:2*radius+1]
		for x := 0; x < width; x += 8 {
			var total, totalSquares archsimd.Int32x8
			for i := range rows {
				total = total.Add(archsimd.LoadInt32x8(rows[i][0][x:]))
				totalSquares = totalSquares.Add(archsimd.LoadInt32x8(rows[i][1][x:]))
			}
			sum, squares := total.ToBits(), totalSquares.ToBits()
			mean := sum.Add(round).ShiftRight(shift).BitsToInt32().AsInt16x16()
			squares = squares.Add(squareRound).ShiftRight(squareShift).Mul(counts)
			variance := squares.BitsToInt32().Sub(mean.DotProductPairs(mean)).Max(archsimd.Int32x8{}).ToBits()
			index := variance.Mul(strengths).Add(varianceRound).ShiftAllRight(20).Min(last).BitsToInt32()
			// The weight is 256 / (index + 1), but the first weight is 255 and the last weight is 0.
			weight := dividend.Div(index.ConvertToFloat32().Add(one)).Add(half).ConvertToInt32().ToBits().Min(last)
			weight = weight.And(last.BitsToInt32().Greater(index).ToInt32x8().ToBits())
			weight.BitsToInt32().Store(to[y][0][x:])
			weight.Mul(sum).Mul(inverses).Add(constantRound).ShiftAllRight(12).BitsToInt32().Store(to[y][1][x:])
		}
	}
	archsimd.ClearAVXUpperBits()
}

// boxesAround adds the factors of the squares around some samples. The weight is 6 for the squares above and below a sample, and 5
// for the squares beside them.
//
// Parameters:
//   - row: the factors for a row.
//   - x: the index of the first square.
func boxesAround(row *[unitStride]int32, x int) archsimd.Int32x8 {
	middle := archsimd.LoadInt32x8(row[x+1:])
	sum := middle.Add(archsimd.LoadInt32x8(row[x:])).Add(archsimd.LoadInt32x8(row[x+2:]))
	return sum.Add(sum.ShiftAllLeft(2)).Add(middle)
}

// smallBoxesAround adds the factors of the nine squares around some samples. The weight is 3 for the corners and 4 for the others.
//
// Parameters:
//   - rows: the factors for three rows.
//   - kind: the index of the factor.
//   - x: the index of the first square.
func smallBoxesAround(rows [][2][unitStride]int32, kind, x int) archsimd.Int32x8 {
	above, row, below := rows[0][kind][x:], rows[1][kind][x:], rows[2][kind][x:]
	corners := archsimd.LoadInt32x8(above).Add(archsimd.LoadInt32x8(above[2:]))
	corners = corners.Add(archsimd.LoadInt32x8(below)).Add(archsimd.LoadInt32x8(below[2:]))
	sum := archsimd.LoadInt32x8(above[1:]).Add(archsimd.LoadInt32x8(below[1:])).Add(corners)
	sum = sum.Add(archsimd.LoadInt32x8(row)).Add(archsimd.LoadInt32x8(row[1:])).Add(archsimd.LoadInt32x8(row[2:]))
	return sum.ShiftAllLeft(2).Sub(corners)
}

// addBoxesAVX2 is [addBoxes] with vectors.
//
// Parameters: refer to addBoxes.
func addBoxesAVX2[P sample](r *restorer, b *restorationBlock[P], first, second int32) {
	firstWeight, secondWeight := archsimd.BroadcastInt32x8(first), archsimd.BroadcastInt32x8(second)
	round, smallRound := archsimd.BroadcastInt32x8(1<<10), archsimd.BroadcastInt32x8(1<<8)
	large, small := r.boxes[1][:], r.boxes[0][:]
	for y := range b.height {
		src := b.src[(y+3)*b.sourceStride+3:]
		isBetween := y&1 == 0 // The row is between two rows of large squares.
		largeRound, largeShift := archsimd.BroadcastInt32x8(1<<7), archsimd.BroadcastUint32x8(8)
		if isBetween {
			largeRound, largeShift = archsimd.BroadcastInt32x8(1<<8), archsimd.BroadcastUint32x8(9)
		}
		for x := 0; x < b.width; x += 8 {
			v := archsimd.LoadInt16x8(src[x:]).ExtendToInt32()
			sum := round
			if first != 0 {
				var factor, constant archsimd.Int32x8
				if isBetween {
					factor = boxesAround(&large[y][0], x).Add(boxesAround(&large[y+2][0], x))
					constant = boxesAround(&large[y][1], x).Add(boxesAround(&large[y+2][1], x))
				} else {
					factor, constant = boxesAround(&large[y+1][0], x), boxesAround(&large[y+1][1], x)
				}
				sum = sum.Add(constant.Sub(factor.Mul(v)).Add(largeRound).ShiftRight(largeShift).Mul(firstWeight))
			}
			if second != 0 {
				factor, constant := smallBoxesAround(small[y:], 0, x), smallBoxesAround(small[y:], 1, x)
				sum = sum.Add(constant.Sub(factor.Mul(v)).Add(smallRound).ShiftAllRight(9).Mul(secondWeight))
			}
			v = v.Add(sum.ShiftAllRight(11))
			v.GetLo().SaturateToInt16Concat(v.GetHi()).Store(r.line[x:])
		}
		storeRows(b.dst[y*b.stride:], 0, r.line[:], 0, b.width, 1, b.most)
	}
	archsimd.ClearAVXUpperBits()
}
