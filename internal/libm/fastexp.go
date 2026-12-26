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

// expSteps is the number of parts between two powers of two in the table for [FastExp].
const expSteps = 128

// expPower is a power of two that is not exact. The correct value is value * (1 + rest).
type expPower struct{ value, rest float64 }

// expPowers has 2^(i/expSteps) for each part.
var expPowers = func() (table [expSteps]expPower) {
	for i := range table {
		x := double{ln2[0], ln2[1]}.mul(double{float64(i) / expSteps, 0})
		power := series(double{1, 0}, x, 1, 1)
		table[i] = expPower{power.high, power.low / power.high}
	}
	return table
}()

// FastExp returns e to the power x. The error is less than 0.52 units in the last place, thus the result is almost always
// the same as from [Exp] and from the GNU C Library. It is fast enough for each sample.
//
// Go preempts long loops, and this can leave the vector registers in a state that makes the assembly code of
// [math.Exp] 50 times slower on some processors. This function does not have that problem.
//
// Parameters:
//   - x: the exponent.
func FastExp(x float64) float64 {
	if !(math.Abs(x) < 700) {
		return math.Exp(x) // The result is near a limit, or x is not a number.
	}
	return fastExponential(double{x, 0})
}

// FastExp2 returns 2 to the power x. Refer to [FastExp].
//
// Parameters:
//   - x: the exponent.
func FastExp2(x float64) float64 {
	if !(math.Abs(x) < 1000) {
		return math.Exp2(x) // The result is near a limit, or x is not a number.
	}
	return fastExponential(double{ln2[0], ln2[1]}.mul(double{x, 0}))
}

// fastExponential returns e to the power x.
//
// Parameters:
//   - x: the exponent, from -700 to 700.
func fastExponential(x double) float64 {
	// x = (k*ln(2) + r*expSteps) / expSteps. The last bits of the first part of ln(2) are zero, so its product is exact.
	const shift = 0x1.8p52
	k := float64(x.high*(expSteps*math.Log2E)) + shift
	steps := int(int32(math.Float64bits(k)))
	k -= shift
	r := x.high - float64(k*(0x1.62e42fefa0000p-1/expSteps)) - float64(k*(0x1.cf79abc9e3b39p-40/expSteps)) + x.low

	power := &expPowers[steps&(expSteps-1)]
	square := float64(r * r)
	rest := power.rest + r + float64(square*(.5+float64(r*(1./6)))) +
		float64(square*square*(1./24+float64(r*(1./120))))
	scale := math.Float64frombits(math.Float64bits(power.value) + uint64(steps>>7)<<52)
	return scale + float64(scale*rest)
}
