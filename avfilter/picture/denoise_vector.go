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

//go:build goexperiment.simd && (amd64 || arm64)

package picture

import "github.com/avsuite-go/ffmpeg/internal/vec"

func init() {
	supported := vec.HasAVX2()
	meanOfRows.Add(vec.NameAVX2, meanOfRowsAVX2, supported)
	moveSquares.Add(vec.NameAVX2, moveSquaresAVX2, supported)
	mixByteRows.Add(vec.NameAVX2, mixByteRowsAVX2, supported)
}

// meanOfRowsAVX2 is [meanOfRowsPlain] with vectors.
//
// Parameters: refer to meanOfRowsPlain.
func meanOfRowsAVX2(dst, row []uint16, m *meanSteps) {
	if len(row) < 8 {
		meanOfRowsPlain(dst, row, m)
		return
	}
	single, limit, one := vec.BroadcastInt32x8(m.single), vec.BroadcastInt32x8(m.total), vec.BroadcastInt32x8(1)
	all := one.Greater(vec.Int32x8{})
	for x := 0; x < len(row); x += 8 {
		x = min(x, len(row)-8) // The last vector can contain some values a second time.
		v := integers(row[x:])
		sum, total := v.ConvertToFloat32(), one.ConvertToFloat32()
		// The masks show the pixels that are not stopped.
		oldSum, nextSum, active, other := vec.Int32x8{}, vec.Int32x8{}, all, all
		for i := range m.steps {
			step := &m.steps[i]
			if m.serial && i == len(m.steps)/2 {
				active, other = other, active
			}
			w := integers(step.row[x:])
			difference := v.Sub(w).Abs()
			differences := oldSum
			if step.side == 1 {
				differences = nextSum
			}
			differences = differences.Add(difference)
			if step.side == 1 {
				nextSum = differences
			} else {
				oldSum = differences
			}
			active = active.And(single.GreaterEqual(difference)).And(limit.GreaterEqual(differences))
			if active.ToBits() == 0 {
				if !m.serial || step.side == 1 {
					break
				}
				continue
			}
			weight := vec.BroadcastFloat32x8(step.weight)
			sum = sum.Add(w.ConvertToFloat32().Mul(weight).Masked(active))
			total = total.Add(weight.Masked(active))
		}
		var result vec.Int32x8
		if m.equal {
			count := total.ConvertToInt32()
			result = sum.ConvertToInt32().Add(count.ShiftAllRight(1)).ConvertToFloat32().Div(total).ConvertToInt32()
		} else {
			result = sum.Div(total).Round().ConvertToInt32()
		}
		result.GetLo().SaturateToUint16Concat(result.GetHi()).Store(dst[x:])
	}
	vec.ClearUpperHalves()
}

// moveSquaresAVX2 is [moveSquaresPlain] with vectors.
//
// Parameters: refer to moveSquaresPlain.
func moveSquaresAVX2(sums []uint32, a, b, oldA, oldB []uint8) {
	a, b = a[:len(sums)], b[:len(sums)]
	if oldA == nil {
		moveSquaresPlain(sums, a, b, nil, nil)
		return
	}
	oldA, oldB = oldA[:len(sums)], oldB[:len(sums)]
	square := func(a, b []uint8) vec.Uint16x16 {
		v, w := vec.LoadUint8x16(a), vec.LoadUint8x16(b)
		difference := v.Max(w).Sub(v.Min(w)).ExtendToUint16()
		return difference.Mul(difference)
	}
	for len(sums) >= 16 {
		added, removed := square(a, b), square(oldA, oldB)
		vec.LoadUint32x8(sums).Add(added.GetLo().ExtendToUint32()).Sub(removed.GetLo().ExtendToUint32()).Store(sums)
		vec.LoadUint32x8(sums[8:]).Add(added.GetHi().ExtendToUint32()).Sub(removed.GetHi().ExtendToUint32()).Store(sums[8:])
		sums, a, b, oldA, oldB = sums[16:], a[16:], b[16:], oldA[16:], oldB[16:]
	}
	vec.ClearUpperHalves()
	moveSquaresPlain(sums, a, b, oldA, oldB)
}

// mixByteRowsAVX2 is [mixTwoRows] with vectors.
//
// Parameters: refer to mixTwoRows.
func mixByteRowsAVX2(dst, a, b []uint8, part uint32) {
	weightA, weightB := vec.BroadcastUint16x16(uint16(128-part)), vec.BroadcastUint16x16(uint16(part))
	half := vec.BroadcastUint16x16(64)
	for len(dst) >= 16 && len(a) >= 16 && len(b) >= 16 {
		sum := vec.LoadUint8x16(a).ExtendToUint16().Mul(weightA).Add(vec.LoadUint8x16(b).ExtendToUint16().Mul(weightB))
		result := sum.Add(half).ShiftAllRight(7)
		lowBytes(result.GetLo(), result.GetHi()).Store(dst)
		dst, a, b = dst[16:], a[16:], b[16:]
	}
	vec.ClearUpperHalves()
	mixTwoRows(dst, a, b, part)
}
