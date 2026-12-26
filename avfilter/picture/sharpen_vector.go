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

func init() { sharpenRow.Add(vec.NameAVX2, sharpenAVX2, vec.HasAVX2()) }

// sharpenAVX2 is a version of [sharpenPlain].
//
// Parameters: refer to sharpenPlain.
func sharpenAVX2(dst []uint16, rows *[3][]uint16, divisor float32, limit int) {
	if len(dst) < 8 {
		sharpenPlain(dst, rows, divisor, limit)
		return
	}
	scale, zero, one := vec.BroadcastFloat32x8(divisor), vec.Float32x8{}, vec.BroadcastFloat32x8(1)
	four, top := vec.BroadcastFloat32x8(4), vec.BroadcastInt32x8(int32(limit))
	total, smallest := vec.BroadcastInt32x8(int32(2*limit+1)), vec.BroadcastInt32x8(1)
	above, center, below := rows[0], rows[1], rows[2]
	for x := 0; x < len(dst); x += 8 {
		x = min(x, len(dst)-8) // The last vector can contain some values a second time.
		up, left, v, right, down := integers(above[x+1:]), integers(center[x:]), integers(center[x+1:]), integers(center[x+2:]), integers(below[x+1:])
		low, high := v.Min(up).Min(left).Min(right).Min(down), v.Max(up).Max(left).Max(right).Max(down)
		a, b, c, d := integers(above[x:]), integers(above[x+2:]), integers(below[x:]), integers(below[x+2:])
		low = low.Add(low.Min(a).Min(b).Min(c).Min(d))
		high = high.Add(high.Max(a).Max(b).Max(c).Max(d))
		amount := low.Min(total.Sub(high)).ConvertToFloat32().Div(high.Max(smallest).ConvertToFloat32()).Max(zero).Min(one)
		weight := amount.Sqrt().Div(scale)
		sum := up.Add(left).Add(right).Add(down).ConvertToFloat32().Mul(weight).Add(v.ConvertToFloat32())
		whole := sum.Div(one.Add(four.Mul(weight))).ConvertToInt32().Max(vec.Int32x8{}).Min(top)
		whole.GetLo().SaturateToUint16Concat(whole.GetHi()).Store(dst[x:])
	}
	vec.ClearUpperHalves()
}
