//go:build goexperiment.simd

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

package audiodsp

import "simd/archsimd"

func init() {
	fused := archsimd.X86.AVX2() && archsimd.X86.FMA()
	MulAddFused.Add("fma3", mulAddFMA3, fused)
	MulAddFused64.Add("fma3", mulAdd64FMA3, fused)
	supported := archsimd.X86.AVX2()
	Overlap.Add("avx2", overlapAVX2, supported)
	Window.Add("avx2", applyWindowAVX2, supported)
	Scale.Add("avx2", scaleAVX2, supported)
	MulAdd.Add("avx2", mulAddAVX2, supported)
	Multiply.Add("avx2", multiplyAVX2, supported)
	Butterfly.Add("avx2", butterflyAVX2, supported)
	Adapt.Add("avx2", adaptAVX2, supported)
	Adapt32.Add("avx2", adapt32AVX2, supported)
	Product.Add("avx2", productAVX2, supported)
	Product16.Add("avx2", product16AVX2, supported)
	WideProduct.Add("avx2", wideProductAVX2, supported)
}

// reversed is the order of the elements that turns a vector around.
var reversed = [8]uint32{7, 6, 5, 4, 3, 2, 1, 0}

// overlapAVX2 is the AVX2 version of [Overlap].
//
// Parameters: refer to Overlap.
func overlapAVX2(dst, last, next, window []float32) {
	n := len(dst) / 2
	reverse := archsimd.LoadUint32x8Array(&reversed)
	i := 0
	for ; i+8 <= n; i += 8 {
		s0, w0 := archsimd.LoadFloat32x8(last[i:]), archsimd.LoadFloat32x8(window[i:])
		s1 := archsimd.LoadFloat32x8(next[n-8-i:]).Permute(reverse)
		w1 := archsimd.LoadFloat32x8(window[2*n-8-i:]).Permute(reverse)
		s0.Mul(w1).Sub(s1.Mul(w0)).Store(dst[i:])
		s0.Mul(w0).Add(s1.Mul(w1)).Permute(reverse).Store(dst[2*n-8-i:])
	}
	archsimd.ClearAVXUpperBits()
	overlapFrom(i, dst, last, next, window)
}

// applyWindowAVX2 is the AVX2 version of [Window].
//
// Parameters: refer to Window.
func applyWindowAVX2(dst, first, second, window []float32) {
	n := len(window)
	reverse := archsimd.LoadUint32x8Array(&reversed)
	i := 0
	for ; i+8 <= n; i += 8 {
		archsimd.LoadFloat32x8(first[i:]).Mul(archsimd.LoadFloat32x8(window[i:])).Store(dst[i:])
		falling := archsimd.LoadFloat32x8(window[n-8-i:]).Permute(reverse)
		archsimd.LoadFloat32x8(second[i:]).Mul(falling).Store(dst[n+i:])
	}
	archsimd.ClearAVXUpperBits()
	applyWindowFrom(i, dst, first, second, window)
}

// scaleAVX2 is the AVX2 version of [Scale].
//
// Parameters: refer to Scale.
func scaleAVX2(dst, src []float32, factor float32) {
	f := archsimd.BroadcastFloat32x8(factor)
	i := 0
	for ; i+8 <= len(src); i += 8 {
		archsimd.LoadFloat32x8(src[i:]).Mul(f).Store(dst[i:])
	}
	archsimd.ClearAVXUpperBits()
	scale(dst[i:], src[i:], factor)
}

// mulAddAVX2 is the AVX2 version of [MulAdd].
//
// Parameters: refer to MulAdd.
func mulAddAVX2(dst, src []float32, factor float32) {
	f := archsimd.BroadcastFloat32x8(factor)
	i := 0
	for ; i+8 <= len(src); i += 8 {
		archsimd.LoadFloat32x8(dst[i:]).Add(archsimd.LoadFloat32x8(src[i:]).Mul(f)).Store(dst[i:])
	}
	archsimd.ClearAVXUpperBits()
	mulAdd(dst[i:], src[i:], factor)
}

// multiplyAVX2 is the AVX2 version of [Multiply].
//
// Parameters: refer to Multiply.
func multiplyAVX2(dst, src []float32) {
	i := 0
	for ; i+8 <= len(src); i += 8 {
		archsimd.LoadFloat32x8(dst[i:]).Mul(archsimd.LoadFloat32x8(src[i:])).Store(dst[i:])
	}
	archsimd.ClearAVXUpperBits()
	multiply(dst[i:], src[i:])
}

// butterflyAVX2 is the AVX2 version of [Butterfly].
//
// Parameters: refer to Butterfly.
func butterflyAVX2(a, b []float32) {
	i := 0
	for ; i+8 <= len(a); i += 8 {
		x, y := archsimd.LoadFloat32x8(a[i:]), archsimd.LoadFloat32x8(b[i:])
		x.Add(y).Store(a[i:])
		x.Sub(y).Store(b[i:])
	}
	archsimd.ClearAVXUpperBits()
	butterfly(a[i:], b[i:])
}

// mulAddFMA3 is the FMA3 version of [MulAddFused].
//
// Parameters: refer to MulAddFused.
func mulAddFMA3(dst, src []float32, factor float32) {
	f := archsimd.BroadcastFloat32x8(factor)
	for len(src) >= 8 && len(dst) >= 8 {
		archsimd.LoadFloat32x8(src).MulAdd(f, archsimd.LoadFloat32x8(dst)).Store(dst)
		dst, src = dst[8:], src[8:]
	}
	if len(src) > 0 {
		s, _ := archsimd.LoadFloat32x8Part(src)
		d, _ := archsimd.LoadFloat32x8Part(dst)
		s.MulAdd(f, d).StorePart(dst)
	}
	archsimd.ClearAVXUpperBits()
}

// mulAdd64FMA3 is the FMA3 version of [MulAddFused64].
//
// Parameters: refer to MulAddFused.
func mulAdd64FMA3(dst, src []float64, factor float64) {
	f := archsimd.BroadcastFloat64x4(factor)
	for len(src) >= 4 && len(dst) >= 4 {
		archsimd.LoadFloat64x4(src).MulAdd(f, archsimd.LoadFloat64x4(dst)).Store(dst)
		dst, src = dst[4:], src[4:]
	}
	if len(src) > 0 {
		s, _ := archsimd.LoadFloat64x4Part(src)
		d, _ := archsimd.LoadFloat64x4Part(dst)
		s.MulAdd(f, d).StorePart(dst)
	}
	archsimd.ClearAVXUpperBits()
}

// adaptAVX2 is the AVX2 version of [Adapt].
//
// Parameters: refer to Adapt.
func adaptAVX2(weights, samples, steps []int16, direction int16) int32 {
	samples, steps = samples[:len(weights)], steps[:len(weights)]
	factor := archsimd.BroadcastInt16x16(direction)
	var sums archsimd.Int32x8
	i := 0
	for ; i+16 <= len(weights); i += 16 {
		w := archsimd.LoadInt16x16(weights[i:])
		sums = sums.Add(w.DotProductPairs(archsimd.LoadInt16x16(samples[i:])))
		w.Add(archsimd.LoadInt16x16(steps[i:]).Mul(factor)).Store(weights[i:])
	}
	return addParts(sums, adapt(weights[i:], samples[i:], steps[i:], direction))
}

// productAVX2 is the AVX2 version of [Product].
//
// Parameters: refer to Product.
func productAVX2(taps, samples []int32) int32 {
	if len(taps) < 8 {
		return product[int32, int32](taps, samples)
	}
	samples = samples[:len(taps)]
	var sums archsimd.Int32x8
	i := 0
	for ; i+8 <= len(taps); i += 8 {
		sums = sums.Add(archsimd.LoadInt32x8(taps[i:]).Mul(archsimd.LoadInt32x8(samples[i:])))
	}
	return addParts(sums, product[int32, int32](taps[i:], samples[i:]))
}

// product16AVX2 is the AVX2 version of [Product16].
//
// Parameters: refer to Product.
func product16AVX2(taps, samples []int16) int32 {
	if len(taps) < 16 {
		return product[int16, int32](taps, samples)
	}
	samples = samples[:len(taps)]
	var sums archsimd.Int32x8
	i := 0
	for ; i+16 <= len(taps); i += 16 {
		sums = sums.Add(archsimd.LoadInt16x16(taps[i:]).DotProductPairs(archsimd.LoadInt16x16(samples[i:])))
	}
	return addParts(sums, product[int16, int32](taps[i:], samples[i:]))
}

// wideProductAVX2 is the AVX2 version of [WideProduct].
//
// Parameters: refer to Product.
func wideProductAVX2(taps, samples []int32) int64 {
	if len(taps) < 8 {
		return product[int32, int64](taps, samples)
	}
	samples = samples[:len(taps)]
	var sums archsimd.Int64x4
	i := 0
	for ; i+8 <= len(taps); i += 8 {
		// Each multiplication uses the elements with an even index.
		a, b := archsimd.LoadInt32x8(taps[i:]), archsimd.LoadInt32x8(samples[i:])
		sums = sums.Add(a.MulWidenEven(b))
		sums = sums.Add(a.AsUint64x4().ShiftAllRight(32).AsInt32x8().MulWidenEven(b.AsUint64x4().ShiftAllRight(32).AsInt32x8()))
	}
	half := sums.GetLo().Add(sums.GetHi())
	sum := half.GetElem(0) + half.GetElem(1)
	archsimd.ClearAVXUpperBits()
	return sum + product[int32, int64](taps[i:], samples[i:])
}

// addParts adds the elements of a vector to a sum.
//
// Parameters:
//   - parts: the vector.
//   - sum: the sum.
func addParts(parts archsimd.Int32x8, sum int32) int32 {
	half := parts.GetLo().Add(parts.GetHi())
	half = half.ConcatAddPairs(half)
	half = half.ConcatAddPairs(half)
	sum += half.GetElem(0)
	archsimd.ClearAVXUpperBits()
	return sum
}

// adapt32AVX2 is the AVX2 version of [Adapt32].
//
// Parameters: refer to Adapt.
func adapt32AVX2(weights []int16, samples []int32, steps []int16, direction int16) int32 {
	samples, steps = samples[:len(weights)], steps[:len(weights)]
	factor := archsimd.BroadcastInt16x8(direction)
	var sums archsimd.Int32x8
	i := 0
	for ; i+8 <= len(weights); i += 8 {
		w := archsimd.LoadInt16x8(weights[i:])
		sums = sums.Add(w.ExtendToInt32().Mul(archsimd.LoadInt32x8(samples[i:])))
		w.Add(archsimd.LoadInt16x8(steps[i:]).Mul(factor)).Store(weights[i:])
	}
	return addParts(sums, adapt(weights[i:], samples[i:], steps[i:], direction))
}
