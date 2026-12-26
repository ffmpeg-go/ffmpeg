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

package libm

import "math"

// The methods and the constants in this file are from the files e_log2f.c, e_logf.c, e_expf.c, e_exp2f.c and e_powf.c in the
// version 2.39 of the GNU C Library, which is Copyright (C) 2017-2024 Free Software Foundation, Inc. Its license is the LGPL,
// version 2.1 or later. The encoder for AAC in FFmpeg compares the results of these functions, and one bit changes its output.

// logarithm contains the values for a part of the interval from 0.7 to 1.4: the inverse of a number near its center, and the
// logarithms of this number.
type logarithm struct{ inverse, binary, natural float64 }

// logarithms contains the parts. The first one starts at logarithmStart.
var logarithms = [16]logarithm{
	{0x1.661ec79f8f3bep+0, -0x1.efec65b963019p-2, -0x1.57bf7808caadep-2},
	{0x1.571ed4aaf883dp+0, -0x1.b0b6832d4fca4p-2, -0x1.2bef0a7c06ddbp-2},
	{0x1.49539f0f010bp+0, -0x1.7418b0a1fb77bp-2, -0x1.01eae7f513a67p-2},
	{0x1.3c995b0b80385p+0, -0x1.39de91a6dcf7bp-2, -0x1.b31d8a68224e9p-3},
	{0x1.30d190c8864a5p+0, -0x1.01d9bf3f2b631p-2, -0x1.6574f0ac07758p-3},
	{0x1.25e227b0b8eap+0, -0x1.97c1d1b3b7afp-3, -0x1.1aa2bc79c81p-3},
	{0x1.1bb4a4a1a343fp+0, -0x1.2f9e393af3c9fp-3, -0x1.a4e76ce8c0e5ep-4},
	{0x1.12358f08ae5bap+0, -0x1.960cbbf788d5cp-4, -0x1.1973c5a611cccp-4},
	{0x1.0953f419900a7p+0, -0x1.a6f9db6475fcep-5, -0x1.252f438e10c1ep-5},
	{1, 0, 0},
	{0x1.e608cfd9a47acp-1, 0x1.338ca9f24f53dp-4, 0x1.aa5aa5df25984p-5},
	{0x1.ca4b31f026aap-1, 0x1.476a9543891bap-3, 0x1.c5e53aa362eb4p-4},
	{0x1.b2036576afce6p-1, 0x1.e840b4ac4e4d2p-3, 0x1.526e57720db08p-3},
	{0x1.9c2d163a1aa2dp-1, 0x1.40645f0c6651cp-2, 0x1.bc2860d22477p-3},
	{0x1.886e6037841edp-1, 0x1.88e9c2c1b9ff8p-2, 0x1.1058bc8a07ee1p-2},
	{0x1.767dcf5534862p-1, 0x1.ce0a44eb17bccp-2, 0x1.4043057b6ee09p-2},
}

// logarithmStart is the start of the first part, as the bits of a float32.
const logarithmStart = 0x3F330000

// These are the bits of the smallest normal number and of infinity.
const (
	smallestNormal = 0x00800000
	infinity       = 0x7F800000
)

// splitNumber divides a number into a power of two and a part of logarithms. The number must be positive and not infinite.
//
// Parameters:
//   - x: the number.
//
// The number is approximately (1+rest)*2^exponent/part.inverse.
func splitNumber(x float32) (part *logarithm, rest, exponent float64) {
	b := math.Float32bits(x)
	if b < smallestNormal {
		b = math.Float32bits(x*(1<<23)) - 23<<23
	}
	b -= logarithmStart
	mantissa := float64(math.Float32frombits(b&(1<<23-1) + logarithmStart))
	part = &logarithms[b>>19&15]
	return part, float64(mantissa*part.inverse) - 1, float64(int32(b) >> 23)
}

// isUsual tells if a number is positive and not infinite.
func isUsual(x float32) bool { return math.Float32bits(x)-1 < infinity-1 }

// Log232 returns the binary logarithm of x with the accuracy of the function log2f in the GNU C Library.
//
// Parameters:
//   - x: the number.
func Log232(x float32) float32 {
	if !isUsual(x) {
		return float32(math.Log2(float64(x)))
	}
	part, r, exponent := splitNumber(x)
	squared := float64(r * r)
	y := float64(0x1.ecabf496832ep-2*r) - 0x1.715479ffae3dep-1
	y += float64(-0x1.712b6f70a7e4dp-2 * squared)
	return float32(float64(y*squared) + (float64(0x1.715475f35c8b8p0*r) + (part.binary + exponent)))
}

// Log32 returns the natural logarithm of x with the accuracy of the function logf in the GNU C Library.
//
// Parameters:
//   - x: the number.
func Log32(x float32) float32 {
	if !isUsual(x) {
		return float32(math.Log(float64(x)))
	}
	part, r, exponent := splitNumber(x)
	squared := float64(r * r)
	y := float64(0x1.5575b0be00b6ap-2*r) - 0x1.ffffef20a4123p-2
	y += float64(-0x1.00ea348b88334p-2 * squared)
	return float32(float64(y*squared) + ((part.natural + float64(exponent*0x1.62e42fefa39efp-1)) + r))
}

// fractionalPowers contains 2^(i/32).
var fractionalPowers = [32]uint64{
	0x3ff0000000000000, 0x3ff059b0d3158574, 0x3ff0b5586cf9890f, 0x3ff11301d0125b51,
	0x3ff172b83c7d517b, 0x3ff1d4873168b9aa, 0x3ff2387a6e756238, 0x3ff29e9df51fdee1,
	0x3ff306fe0a31b715, 0x3ff371a7373aa9cb, 0x3ff3dea64c123422, 0x3ff44e086061892d,
	0x3ff4bfdad5362a27, 0x3ff5342b569d4f82, 0x3ff5ab07dd485429, 0x3ff6247eb03a5585,
	0x3ff6a09e667f3bcd, 0x3ff71f75e8ec5f74, 0x3ff7a11473eb0187, 0x3ff82589994cce13,
	0x3ff8ace5422aa0db, 0x3ff93737b0cdc5e5, 0x3ff9c49182a3f090, 0x3ffa5503b23e255d,
	0x3ffae89f995ad3ad, 0x3ffb7f76f2fb5e47, 0x3ffc199bdd85529c, 0x3ffcb720dcef9069,
	0x3ffd5818dcfba487, 0x3ffdfc97337b9b5f, 0x3ffea4afa2a490da, 0x3fff50765b6e4540,
}

// binaryPower returns 2^x with the accuracy of a float32.
//
// Parameters:
//   - x: the exponent. Its magnitude must be less than 1000.
func binaryPower(x float64) float64 {
	k := math.RoundToEven(x * 32)
	return scaledPower(int64(k), x-float64(k/32), 0x1.c6af84b912394p-5, 0x1.ebfce50fac4f3p-3, 0x1.62e42ff0c52d6p-1)
}

// scaledPower returns 2^(k/32) * (1 + a*r^3 + b*r^2 + c*r).
//
// Parameters:
//   - k: the number of steps.
//   - r: the distance from the step.
//   - a, b, c: the coefficients of the polynomial.
func scaledPower(k int64, r, a, b, c float64) float64 {
	scale := math.Float64frombits(fractionalPowers[k&31] + uint64(k>>5)<<52)
	y := float64((float64(a*r)+b)*float64(r*r)) + (float64(c*r) + 1)
	return y * scale
}

// Exp232 returns 2^x with the accuracy of the function exp2f in the GNU C Library.
//
// Parameters:
//   - x: the exponent.
func Exp232(x float32) float32 {
	if !(x > -150 && x < 128) {
		return float32(math.Exp2(float64(x)))
	}
	return float32(binaryPower(float64(x)))
}

// Exp32 returns e^x with the accuracy of the function expf in the GNU C Library.
//
// Parameters:
//   - x: the exponent.
func Exp32(x float32) float32 {
	if !(x > -104 && x < 89) {
		return float32(math.Exp(float64(x)))
	}
	z := float64(float64(0x1.71547652b82fep+5) * float64(x))
	k := math.RoundToEven(z)
	return float32(scaledPower(int64(k), z-k, 0x1.c6af84b912394p-20, 0x1.ebfce50fac4f3p-13, 0x1.62e42ff0c52d6p-6))
}

// Pow32 returns x^y with the accuracy of the function powf in the GNU C Library.
//
// Parameters:
//   - x: the number.
//   - y: the exponent.
func Pow32(x, y float32) float32 {
	if !isUsual(x) || !isUsual(y) && !isUsual(-y) {
		return float32(math.Pow(float64(x), float64(y)))
	}
	part, r, exponent := splitNumber(x)
	squared := float64(r * r)
	first := float64(0x1.27616c9496e0bp-2*r) - 0x1.71969a075c67ap-2
	second := float64(0x1.ec70a6ca7baddp-2*r) - 0x1.7154748bef6c8p-1
	third := float64(0x1.71547652ab82bp0*r) + (part.binary + exponent)
	logarithm := float64(float64(y) * (float64(first*float64(squared*squared)) + (float64(second*squared) + third)))
	return float32(binaryPower(min(max(logarithm, -200), 200)))
}

// Log1032 calculates the base-10 logarithm of a float32. The result is the same as that of log10f in glibc.
//
// Parameters:
//   - x: the argument.
func Log1032(x float32) float32 {
	const (
		perNatural = float32(4.3429449201e-01) // 1 / ln(10)
		high       = float32(3.0102920532e-01) // The first bits of log10(2).
		low        = float32(7.9034151668e-07) // The other bits.
		smallest   = 0x1p-126
	)
	exponent := 0
	if x < smallest && x > 0 {
		x *= 1 << 25
		exponent = -25
	}
	if !isUsual(x) {
		return float32(math.Log10(float64(x)))
	}
	bits := int32(math.Float32bits(x))
	exponent += int(bits>>23) - 127
	negative := 0
	if exponent < 0 {
		negative = 1
	}
	fraction := math.Float32frombits(uint32(bits&0x7fffff | int32(127-negative)<<23))
	y := float32(exponent + negative)
	return float32(float32(y*low)+float32(perNatural*Log32(fraction))) + float32(y*high)
}
