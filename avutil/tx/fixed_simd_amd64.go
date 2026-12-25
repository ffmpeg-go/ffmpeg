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

package tx

import (
	"math"
	"math/bits"
	"simd/archsimd"
)

// fixedEighth contains the factors for the length 8. The first half of the factors is conjugated. The factor 1 has the
// value 0 here, because the calculation does not use it.
var fixedEighth = func() [8]int32 {
	r := convert[int32](math.Sqrt2 / 2)
	return [8]int32{0, 0, r, -r, 0, 0, r, r}
}()

// These are the parameters of [fixedSigns].
var (
	fixedSecondOfPair  = [8]int32{1, 1, -1, -1, 1, 1, -1, -1} // It changes the second number of each pair.
	fixedHighHalf      = [8]int32{1, 1, 1, 1, -1, -1, -1, -1} // It changes the last two numbers.
	fixedHighImaginary = [8]int32{1, 1, 1, 1, 1, -1, 1, -1}   // It changes the imaginary parts of the last two numbers.
	fixedLastStep      = [8]int32{1, 1, 1, -1, -1, -1, -1, 1} // It is for the last step of a transform with the length 4.
	fixedImaginary     = [8]int32{1, -1, 1, -1, 1, -1, 1, -1} // It changes all imaginary parts.
)

// fixedSigns changes the signs of some numbers.
//
// Parameters:
//   - x: the numbers.
//   - factors: -1 for the numbers to change, and 1 for the others.
func fixedSigns(x archsimd.Int32x8, factors *[8]int32) archsimd.Int32x8 {
	return x.MulSign(archsimd.LoadInt32x8Array(factors))
}

// fixedSwap exchanges the real and the imaginary parts.
//
// Parameters:
//   - x: the numbers.
func fixedSwap(x archsimd.Int32x8) archsimd.Int32x8 { return x.PermuteScalarsGrouped(1, 0, 3, 2) }

// fixedTimes returns the products of complex numbers. Refer to [Complex.times].
//
// Parameters:
//   - z: the first factors.
//   - w: the second factors.
func fixedTimes(z, w archsimd.Int32x8) archsimd.Int32x8 {
	// The multiplications use only the even elements of the vectors.
	zi, wi := z.PermuteScalarsGrouped(1, 1, 3, 3), w.PermuteScalarsGrouped(1, 1, 3, 3)
	half := archsimd.BroadcastInt64x4(half)
	re := z.MulWidenEven(w).Sub(zi.MulWidenEven(wi)).Add(half).AsUint64x4().ShiftAllRight(31)
	im := z.MulWidenEven(wi).Add(zi.MulWidenEven(w)).Add(half).AsUint64x4().ShiftAllLeft(1)
	return re.AsInt32x8().IfElse(loadMask(&realParts), im.AsInt32x8())
}

// fixedPairs returns the transforms with the length 2 of the numbers 0 and 1, and of the numbers 2 and 3.
//
// Parameters:
//   - x: the numbers.
func fixedPairs(x archsimd.Int32x8) archsimd.Int32x8 {
	return fixedSigns(x.PermuteScalarsGrouped(2, 3, 2, 3), &fixedSecondOfPair).Add(x.PermuteScalarsGrouped(0, 1, 0, 1))
}

// fixedFFTAVX2 is the AVX2 version of [splitRadixFFT].
//
// Parameters: refer to splitRadixFFT.
func fixedFFTAVX2(dst, src []Complex[int32], tab *tables[int32]) {
	if len(dst) < 4 {
		splitRadixFFT(dst, src, tab)
		return
	}
	fixedParts(dst, src, tab)
	archsimd.ClearAVXUpperBits()
}

// fixedParts calculates a transform with a length of 4 or more. It calls itself for the three parts.
//
// Parameters: refer to splitRadixFFT.
func fixedParts(dst, src []Complex[int32], tab *tables[int32]) {
	n := len(dst)
	src = src[:n]
	switch n {
	case 4:
		fixedFour(archsimd.LoadInt32x8Array(load4(src, 0))).StoreArray(load4(dst, 0))
	case 8:
		a := fixedFour(archsimd.LoadInt32x8Array(load4(src, 0)))
		x := fixedPairs(archsimd.LoadInt32x8Array(load4(src, 4)))
		w := archsimd.LoadInt32x8Array(&fixedEighth)
		x = x.IfElse(loadMask(&noFactor), fixedTimes(x, w))
		// Calculate the sums and then the differences, and multiply the differences by -i.
		u, v := x.ConcatPermute128Scalars(0, 0, x), x.ConcatPermute128Scalars(1, 1, x)
		x = u.Add(fixedSigns(v, &fixedHighHalf))
		x = x.Permute(archsimd.LoadUint32x8Array(&swapHighOrder))
		x = fixedSigns(x, &fixedHighImaginary)
		a.Add(x).StoreArray(load4(dst, 0))
		a.Sub(x).StoreArray(load4(dst, 4))
	default:
		fixedParts(dst[:n/2], src[:n/2], tab)
		fixedParts(dst[n/2:][:n/4], src[n/2:][:n/4], tab)
		fixedParts(dst[n/4*3:], src[n/4*3:], tab)
		fixedCombine(dst, tab.cos(bits.Len(uint(n))-1))
	}
}

// fixedFour returns the transform with the length 4.
//
// Parameters:
//   - x: the numbers.
func fixedFour(x archsimd.Int32x8) archsimd.Int32x8 {
	x = fixedPairs(x)
	a, b := x.ConcatPermute128Scalars(0, 0, x), x.ConcatPermute128Scalars(1, 1, x)
	// Multiply the second number of b by -i. The second half of the result contains the differences.
	b = fixedSigns(b.PermuteScalarsGrouped(0, 1, 3, 2), &fixedLastStep)
	return a.Add(b)
}

// fixedCombine is the AVX2 version of [combine] for 16 or more numbers.
//
// Parameters: refer to combine.
func fixedCombine(z []Complex[int32], cos []int32) {
	n := len(z) / 4
	z0, z1, z2, z3 := z[:n], z[n:][:n], z[2*n:][:n], z[3*n:][:n]
	cos = cos[:n+1]
	order := archsimd.LoadUint32x8Array(&factorOrder)
	for i := 0; i < n; i += 4 {
		var w archsimd.Int32x8
		w = w.SetLo(archsimd.LoadInt32x4(cos[i:])).SetHi(archsimd.LoadInt32x4(cos[n-i-3:])).Permute(order)
		a, b := archsimd.LoadInt32x8Array(load4(z0, i)), archsimd.LoadInt32x8Array(load4(z1, i))
		u, v := archsimd.LoadInt32x8Array(load4(z2, i)), archsimd.LoadInt32x8Array(load4(z3, i))
		if n > 4 {
			u, v = fixedTimes(u, fixedSigns(w, &fixedImaginary)), fixedTimes(v, w)
		} else { // The first factor of a short transform is 1.
			first := loadMask(&firstOnly)
			u, v = u.IfElse(first, fixedTimes(u, fixedSigns(w, &fixedImaginary))), v.IfElse(first, fixedTimes(v, w))
		}
		sum, difference := u.Add(v), fixedSigns(fixedSwap(u.Sub(v)), &fixedImaginary)
		a.Add(sum).StoreArray(load4(z0, i))
		a.Sub(sum).StoreArray(load4(z2, i))
		b.Add(difference).StoreArray(load4(z1, i))
		b.Sub(difference).StoreArray(load4(z3, i))
	}
}

// fixedRotateAVX2 is the AVX2 version of [rotate].
//
// Parameters: refer to rotate.
func fixedRotateAVX2(z, w []Complex[int32]) {
	i := 0
	for ; i+4 <= len(z); i += 4 {
		x, y := archsimd.LoadInt32x8Array(load4(z, i)), archsimd.LoadInt32x8Array(load4(w, i))
		fixedTimes(x, y).StoreArray(load4(z, i))
	}
	archsimd.ClearAVXUpperBits()
	rotate(z[i:], w[i:])
}

// fixedUnfoldAVX2 is the AVX2 version of [unfold].
//
// Parameters: refer to unfold.
func fixedUnfoldAVX2(z, w []Complex[int32], inverse bool) {
	half, i := len(z)/2, 0
	real, reverse := loadMask(&realParts), archsimd.LoadUint32x8Array(&reverseOrder)
	for ; i+4 <= half; i += 4 {
		a, b := half+i, half-4-i
		x, y := archsimd.LoadInt32x8Array(load4(z, a)), archsimd.LoadInt32x8Array(load4(z, b)).Permute(reverse)
		wx := fixedSwap(archsimd.LoadInt32x8Array(load4(w, a)))
		wy := fixedSwap(archsimd.LoadInt32x8Array(load4(w, b)).Permute(reverse))
		if inverse {
			x, y = fixedTimes(fixedSwap(x), wx), fixedTimes(fixedSwap(y), wy)
		} else {
			x, y = fixedSwap(fixedTimes(x, wx)), fixedSwap(fixedTimes(y, wy))
		}
		x.IfElse(real, y).StoreArray(load4(z, a))
		y.IfElse(real, x).Permute(reverse).StoreArray(load4(z, b))
	}
	archsimd.ClearAVXUpperBits()
	unfoldFrom(z, w, inverse, i)
}
