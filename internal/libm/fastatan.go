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

// atanSteps is the number of parts between 0 and 1 in the table for [FastAtan].
const atanSteps = 128

// atanTable has the arc tangents of the multiples of 1/atanSteps.
var atanTable = func() (table [atanSteps + 1]double) {
	for i := range table[1:] {
		x := float64(i+1) / atanSteps
		angle := math.Atan(x)
		// Refer to [Atan2] for this correction.
		sin, cos := sineCosine(angle)
		across := cos.mul(double{x, 0}).add(sin.neg())
		along := sin.mul(double{x, 0}).add(cos)
		table[i+1] = double{angle, 0}.add(across.quo(along))
	}
	return table
}()

// FastAtan returns the arc tangent of x. The error is less than 0.52 units in the last place, thus the result is almost always
// the same as from [Atan2] and from the GNU C Library. It is fast enough for each sample.
//
// Parameters:
//   - x: the argument.
func FastAtan(x float64) float64 {
	size, low, inverse := math.Abs(x), 0., false
	if !(size < 0x1p60) {
		return math.Atan(x)
	}
	if size > 1 { // atan(x) = pi/2 - atan(1/x).
		inverted := 1 / size
		size, low, inverse = inverted, float64(-math.FMA(inverted, size, -1)*inverted), true
	}
	index := int(float64(size*atanSteps) + 0.5)
	point := float64(float64(index) * (1. / atanSteps))
	t := (size - point + low) / (1 + float64(size*point))
	if index == 0 {
		t = size
	} else {
		low = 0
	}
	square := float64(t * t)
	rest := low - float64(t*square*(1./3-float64(square*(1./5-float64(square*(1./7-float64(square*(1./9))))))))

	base := atanTable[index]
	if inverse {
		base, t, rest = double{halfPi[0], halfPi[1] - base.low}.add(double{-base.high, 0}), -t, -rest
	}
	result := base.high + (t + (base.low + rest))
	if index == 0 && !inverse {
		result = t + rest
	}
	return math.Copysign(result, x)
}
