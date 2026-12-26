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

//go:build goexperiment.simd

package picture

import "simd/archsimd"

func init() { grainRow.Add("avx2", grainAVX2, archsimd.X86.AVX2()) }

// grainVectors contains the center and the neighbors for 16 values.
type grainVectors struct {
	center archsimd.Int16x16
	around [8]archsimd.Int16x16
}

// grainAVX2 is a version of [grainPlain].
//
// Parameters: refer to grainPlain.
func grainAVX2(dst []uint16, rows *[3][]uint16, mode int) {
	if len(dst) < 16 {
		grainPlain(dst, rows, mode)
		return
	}
	var v grainVectors
	for x := 0; x < len(dst); x += 16 {
		x = min(x, len(dst)-16) // The last vector can contain some values a second time.
		v.center = archsimd.LoadUint16x16(rows[1][x+2:]).BitsToInt16()
		for i := range 3 {
			v.around[i] = archsimd.LoadUint16x16(rows[0][x+1+i:]).BitsToInt16()
			v.around[5+i] = archsimd.LoadUint16x16(rows[2][x+1+i:]).BitsToInt16()
		}
		v.around[3] = archsimd.LoadUint16x16(rows[1][x+1:]).BitsToInt16()
		v.around[4] = archsimd.LoadUint16x16(rows[1][x+3:]).BitsToInt16()
		v.calculate(mode).ToBits().Store(dst[x:])
	}
	archsimd.ClearAVXUpperBits()
}

// calculate is a version of the functions from [grainFunction].
//
// Parameters:
//   - mode: the number of the function.
func (v *grainVectors) calculate(mode int) archsimd.Int16x16 {
	c, a := v.center, &v.around
	switch {
	case mode == 1:
		low, high := a[0], a[0]
		for _, n := range a[1:] {
			low, high = low.Min(n), high.Max(n)
		}
		return c.Max(low).Min(high)
	case mode <= 4:
		for _, pair := range sortingNetwork {
			low, high := a[pair[0]&7], a[pair[1]&7]
			a[pair[0]&7], a[pair[1]&7] = low.Min(high), low.Max(high)
		}
		return c.Max(a[mode-1]).Min(a[8-mode])
	case mode <= 9 || mode == 18:
		low, high := v.choose(&pairCosts[mode])
		return c.Max(low).Min(high)
	case mode == 10:
		return v.nearest()
	case mode <= 12:
		sides, corners := a[1].Add(a[3]).Add(a[4]).Add(a[6]), a[0].Add(a[2]).Add(a[5]).Add(a[7])
		return c.Add(c).Add(sides).ShiftAllLeft(1).Add(corners).Add(archsimd.BroadcastInt16x16(8)).ShiftAllRight(4)
	case mode <= 14:
		low, high := v.choose(&pairCosts[mode])
		return low.Add(high).Add(archsimd.BroadcastInt16x16(1)).ShiftAllRight(1)
	case mode <= 16:
		low, high := v.choose(&pairCosts[mode])
		sum := a[1].Add(a[6]).ShiftAllLeft(1).Add(a[0]).Add(a[2]).Add(a[5]).Add(a[7])
		return sum.Add(archsimd.BroadcastInt16x16(4)).ShiftAllRight(3).Max(low).Min(high)
	case mode == 17:
		low, high := v.pair(0)
		for i := 1; i < 4; i++ {
			nextLow, nextHigh := v.pair(i)
			low, high = low.Max(nextLow), high.Min(nextHigh)
		}
		return c.Max(low.Min(high)).Min(low.Max(high))
	case mode <= 20:
		sum := archsimd.BroadcastInt16x16(4)
		for _, n := range a {
			sum = sum.Add(n)
		}
		if mode == 19 {
			return sum.ShiftAllRight(3)
		}
		return sum.Add(c).MulHigh(archsimd.BroadcastInt16x16(7282)) // This divides by 9.
	case mode <= 22:
		one := archsimd.BroadcastInt16x16(1)
		round := archsimd.BroadcastInt16x16(int16(mode - 21))
		low, high := archsimd.BroadcastInt16x16(255), archsimd.Int16x16{}
		for i := range 4 {
			sum := a[i].Add(a[7-i])
			low, high = low.Min(sum.Add(round).ShiftAllRight(1)), high.Max(sum.Add(one).ShiftAllRight(1))
		}
		return c.Max(low).Min(high)
	}
	down, up := archsimd.Int16x16{}, archsimd.Int16x16{}
	for i := range 4 {
		low, high := v.pair(i)
		above, below, spread := c.Sub(high), low.Sub(c), high.Sub(low)
		if mode == 23 {
			down, up = down.Max(above.Min(spread)), up.Max(below.Min(spread))
		} else {
			down, up = down.Max(above.Min(spread.Sub(above))), up.Max(below.Min(spread.Sub(below)))
		}
	}
	return c.Sub(down).Add(up)
}

// pair returns the lower and the higher values of a pair of neighbors.
//
// Parameters:
//   - i: the index of the pair.
func (v *grainVectors) pair(i int) (low, high archsimd.Int16x16) {
	return v.around[i].Min(v.around[7-i]), v.around[i].Max(v.around[7-i])
}

// choose is a version of [pairCost.choose].
//
// Parameters:
//   - p: the cost.
func (v *grainVectors) choose(p *pairCost) (bestLow, bestHigh archsimd.Int16x16) {
	order := pairOrder[:]
	if p.diagonal {
		order = order[:3]
	}
	factor, spread := archsimd.BroadcastInt16x16(int16(p.distance)), archsimd.BroadcastInt16x16(int16(p.spread))
	best := archsimd.BroadcastInt16x16(1<<15 - 1)
	for _, i := range order {
		low, high := v.pair(i)
		below, above := low.Sub(v.center), v.center.Sub(high)
		cost := below.Max(above).Max(archsimd.Int16x16{}).Mul(factor).Add(high.Sub(low).Mul(spread))
		if p.farthest {
			cost = v.center.Sub(low).Max(high.Sub(v.center))
		}
		worse := cost.Greater(best)
		best, bestLow, bestHigh = best.IfElse(worse, cost), bestLow.IfElse(worse, low), bestHigh.IfElse(worse, high)
	}
	return bestLow, bestHigh
}

// nearest is a version of [nearestNeighbor].
func (v *grainVectors) nearest() (nearest archsimd.Int16x16) {
	best := archsimd.BroadcastInt16x16(256)
	for _, i := range neighborOrder {
		d := v.center.Sub(v.around[i]).Abs()
		worse := d.Greater(best)
		best, nearest = best.IfElse(worse, d), nearest.IfElse(worse, v.around[i])
	}
	return nearest
}
