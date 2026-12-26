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

// floatEighth contains the factors for the length 8. The first half of the factors is conjugated. The factor 1 has the
// value 0 here, because the calculation does not use it.
var floatEighth = func() [8]float32 {
	r := convert[float32](math.Sqrt2 / 2)
	return [8]float32{0, 0, r, -r, 0, 0, r, r}
}()

// These are the parameters of [floatSigns].
var (
	floatSecondOfPair  = [8]uint32{0, 0, 1 << 31, 1 << 31, 0, 0, 1 << 31, 1 << 31} // It changes the second number of each pair.
	floatHighHalf      = [8]uint32{0, 0, 0, 0, 1 << 31, 1 << 31, 1 << 31, 1 << 31} // It changes the last two numbers.
	floatHighImaginary = [8]uint32{0, 0, 0, 0, 0, 1 << 31, 0, 1 << 31}             // It changes the imaginary parts of the last two numbers.
	floatLastStep      = [8]uint32{0, 0, 0, 1 << 31, 1 << 31, 1 << 31, 1 << 31, 0} // It is for the last step of a transform with the length 4.
	floatImaginary     = [8]uint32{0, 1 << 31, 0, 1 << 31, 0, 1 << 31, 0, 1 << 31} // It changes all imaginary parts.
)

// floatSigns changes the signs of some numbers.
//
// Parameters:
//   - x: the numbers.
//   - mask: 1<<31 for the numbers to change, and 0 for the others.
func floatSigns(x archsimd.Float32x8, mask *[8]uint32) archsimd.Float32x8 {
	return x.ToBits().Xor(archsimd.LoadUint32x8Array(mask)).BitsToFloat32()
}

// floatSwap exchanges the real and the imaginary parts.
//
// Parameters:
//   - x: the numbers.
func floatSwap(x archsimd.Float32x8) archsimd.Float32x8 {
	return x.ConcatPermuteScalarsGrouped(1, 0, 3, 2, x)
}

// floatTimes returns the products of complex numbers. Refer to [Complex.times].
//
// Parameters:
//   - z: the first factors.
//   - w: the second factors.
func floatTimes(z, w archsimd.Float32x8) archsimd.Float32x8 {
	re, im := w.ConcatPermuteScalarsGrouped(0, 0, 2, 2, w), w.ConcatPermuteScalarsGrouped(1, 1, 3, 3, w)
	return z.Mul(re).AddOddSubEven(floatSwap(z).Mul(im))
}

// floatPairs returns the transforms with the length 2 of the numbers 0 and 1, and of the numbers 2 and 3.
//
// Parameters:
//   - x: the numbers.
func floatPairs(x archsimd.Float32x8) archsimd.Float32x8 {
	return floatSigns(x.ConcatPermuteScalarsGrouped(2, 3, 2, 3, x), &floatSecondOfPair).Add(x.ConcatPermuteScalarsGrouped(0, 1, 0, 1, x))
}

// floatFFTAVX2 is the AVX2 version of [splitRadixFFT].
//
// Parameters: refer to splitRadixFFT.
func floatFFTAVX2(dst, src []Complex[float32], tab *tables[float32]) {
	if len(dst) < 4 {
		splitRadixFFT(dst, src, tab)
		return
	}
	floatParts(dst, src, tab)
	archsimd.ClearAVXUpperBits()
}

// floatParts calculates a transform with a length of 4 or more. It calls itself for the three parts.
//
// Parameters: refer to splitRadixFFT.
func floatParts(dst, src []Complex[float32], tab *tables[float32]) {
	n := len(dst)
	src = src[:n]
	switch n {
	case 4:
		floatFour(archsimd.LoadFloat32x8Array(load4(src, 0))).StoreArray(load4(dst, 0))
	case 8:
		a := floatFour(archsimd.LoadFloat32x8Array(load4(src, 0)))
		x := floatPairs(archsimd.LoadFloat32x8Array(load4(src, 4)))
		w := archsimd.LoadFloat32x8Array(&floatEighth)
		x = x.IfElse(loadMask(&noFactor), floatTimes(x, w))
		// Calculate the sums and then the differences, and multiply the differences by -i.
		u, v := x.ConcatPermute128Scalars(0, 0, x), x.ConcatPermute128Scalars(1, 1, x)
		x = u.Add(floatSigns(v, &floatHighHalf))
		x = x.Permute(archsimd.LoadUint32x8Array(&swapHighOrder))
		x = floatSigns(x, &floatHighImaginary)
		a.Add(x).StoreArray(load4(dst, 0))
		a.Sub(x).StoreArray(load4(dst, 4))
	default:
		floatParts(dst[:n/2], src[:n/2], tab)
		floatParts(dst[n/2:][:n/4], src[n/2:][:n/4], tab)
		floatParts(dst[n/4*3:], src[n/4*3:], tab)
		floatCombine(dst, tab.cos(bits.Len(uint(n))-1))
	}
}

// floatFour returns the transform with the length 4.
//
// Parameters:
//   - x: the numbers.
func floatFour(x archsimd.Float32x8) archsimd.Float32x8 {
	x = floatPairs(x)
	a, b := x.ConcatPermute128Scalars(0, 0, x), x.ConcatPermute128Scalars(1, 1, x)
	// Multiply the second number of b by -i. The second half of the result contains the differences.
	b = floatSigns(b.ConcatPermuteScalarsGrouped(0, 1, 3, 2, b), &floatLastStep)
	return a.Add(b)
}

// floatCombine is the AVX2 version of [combine] for 16 or more numbers.
//
// Parameters: refer to combine.
func floatCombine(z []Complex[float32], cos []float32) {
	n := len(z) / 4
	z0, z1, z2, z3 := z[:n], z[n:][:n], z[2*n:][:n], z[3*n:][:n]
	cos = cos[:n+1]
	order := archsimd.LoadUint32x8Array(&factorOrder)
	negative := archsimd.BroadcastUint32x8(1 << 31)
	for i := 0; i < n; i += 4 {
		var w archsimd.Float32x8
		w = w.SetLo(archsimd.LoadFloat32x4(cos[i:])).SetHi(archsimd.LoadFloat32x4(cos[n-i-3:])).Permute(order)
		a, b := archsimd.LoadFloat32x8Array(load4(z0, i)), archsimd.LoadFloat32x8Array(load4(z1, i))
		u, v := archsimd.LoadFloat32x8Array(load4(z2, i)), archsimd.LoadFloat32x8Array(load4(z3, i))
		re, im := w.ConcatPermuteScalarsGrouped(0, 0, 2, 2, w), w.ConcatPermuteScalarsGrouped(1, 1, 3, 3, w)
		u = u.Mul(re).AddOddSubEven(floatSwap(u).Mul(im.ToBits().Xor(negative).BitsToFloat32()))
		v = v.Mul(re).AddOddSubEven(floatSwap(v).Mul(im))
		sum, difference := u.Add(v), floatSigns(floatSwap(u.Sub(v)), &floatImaginary)
		a.Add(sum).StoreArray(load4(z0, i))
		a.Sub(sum).StoreArray(load4(z2, i))
		b.Add(difference).StoreArray(load4(z1, i))
		b.Sub(difference).StoreArray(load4(z3, i))
	}
}

// floatRotateAVX2 is the AVX2 version of [rotate].
//
// Parameters: refer to rotate.
func floatRotateAVX2(z, w []Complex[float32]) {
	i := 0
	for ; i+4 <= len(z); i += 4 {
		x, y := archsimd.LoadFloat32x8Array(load4(z, i)), archsimd.LoadFloat32x8Array(load4(w, i))
		floatTimes(x, y).StoreArray(load4(z, i))
	}
	archsimd.ClearAVXUpperBits()
	rotate(z[i:], w[i:])
}

// floatUnfoldAVX2 is the AVX2 version of [unfold].
//
// Parameters: refer to unfold.
func floatUnfoldAVX2(z, w []Complex[float32], inverse bool) {
	half, i := len(z)/2, 0
	real, reverse := loadMask(&realParts), archsimd.LoadUint32x8Array(&reverseOrder)
	for ; i+4 <= half; i += 4 {
		a, b := half+i, half-4-i
		x, y := archsimd.LoadFloat32x8Array(load4(z, a)), archsimd.LoadFloat32x8Array(load4(z, b)).Permute(reverse)
		wx := floatSwap(archsimd.LoadFloat32x8Array(load4(w, a)))
		wy := floatSwap(archsimd.LoadFloat32x8Array(load4(w, b)).Permute(reverse))
		if inverse {
			x, y = floatTimes(floatSwap(x), wx), floatTimes(floatSwap(y), wy)
		} else {
			x, y = floatSwap(floatTimes(x, wx)), floatSwap(floatTimes(y, wy))
		}
		x.IfElse(real, y).StoreArray(load4(z, a))
		y.IfElse(real, x).Permute(reverse).StoreArray(load4(z, b))
	}
	archsimd.ClearAVXUpperBits()
	unfoldFrom(z, w, inverse, i)
}

// floatSeparateAVX2 is the AVX2 version of [separate].
//
// Parameters: refer to separate.
func floatSeparateAVX2(data []Complex[float32], factors []float32) {
	n, quarter, i := len(data), len(data)/2, 1
	cos, sin := factors[8:][:quarter], factors[8+quarter:][:quarter]
	var evenFactors, oddFactors [8]float32
	for j := range evenFactors {
		evenFactors[j], oddFactors[j] = factors[4+j%2], factors[6+j%2]
	}
	even, odd := archsimd.LoadFloat32x8Array(&evenFactors), archsimd.LoadFloat32x8Array(&oddFactors)
	reverse, pairs := archsimd.LoadUint32x8Array(&reverseOrder), archsimd.LoadUint32x8Array(&pairOrder)
	for ; i+4 <= quarter; i += 4 {
		a := archsimd.LoadFloat32x8Array(load4(data, i))
		b := floatSigns(archsimd.LoadFloat32x8Array(load4(data, n-i-3)).Permute(reverse), &floatImaginary) // The conjugate values.
		var w archsimd.Float32x8
		w = w.SetLo(archsimd.LoadFloat32x4(cos[i:])).SetHi(archsimd.LoadFloat32x4(sin[i:])).Permute(pairs)
		x, y := a.Add(b).Mul(even), floatTimes(floatSwap(a.Sub(b)).Mul(odd), w)
		y.Add(floatSigns(x, &floatImaginary)).StoreArray(load4(data, i))
		x.AddOddSubEven(y).Permute(reverse).StoreArray(load4(data, n-i-3))
	}
	archsimd.ClearAVXUpperBits()
	separateFrom(data, factors, i)
}

// floatAddProductsAVX2 is the AVX2 version of [addProducts].
//
// Parameters: refer to addProducts.
func floatAddProductsAVX2(sum, a, b []Complex[float32]) {
	i := 0
	for ; i+4 <= len(sum); i += 4 {
		x, y := archsimd.LoadFloat32x8Array(load4(a, i)), archsimd.LoadFloat32x8Array(load4(b, i))
		archsimd.LoadFloat32x8Array(load4(sum, i)).Add(floatTimes(x, y)).StoreArray(load4(sum, i))
	}
	archsimd.ClearAVXUpperBits()
	addProducts(sum[i:], a[i:], b[i:])
}
