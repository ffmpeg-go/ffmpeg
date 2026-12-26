// sine and cosine from a table
//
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

// sineSteps is the number of table entries for each radian.
const sineSteps = 256

// tablePoint has the sine and the cosine of an angle.
type tablePoint struct{ sin, cos double }

// sineTable has the points for the angles from 0 to pi/4.
var sineTable = makeSineTable()

// makeSineTable calculates the table.
func makeSineTable() (table [sineSteps*4/5 + 1]tablePoint) {
	for i := range table {
		x := float64(i) / sineSteps
		square := twoProduct(x, x).neg()
		table[i].sin, table[i].cos = double{x, 0}.mul(sineSeries.sum(square)), cosineSeries.sum(square)
	}
	return table
}

// reduceSmall is a fast version of [reduce] for a quarter turn.
//
// The result is not accurate enough if it is false: this occurs for a large angle, and near a multiple of pi/2.
//
// Parameters:
//   - x: the angle.
//   - n: the number of quarter turns to subtract.
func reduceSmall(x, n float64) (double, bool) {
	if n == 0 {
		return double{x, 0}, true
	}
	// The first difference is exact. The error of the second one is less than 2^-86.
	r := twoSum(math.FMA(-n, halfPi[0], x), -n*halfPi[1])
	return r, math.Abs(n) < 1<<20 && math.Abs(r.high) > 0x1p-20
}

// tableSine returns the sine of x + turns*pi/2. It is much faster than [quick]. The result ok is false if the error can change the
// last bit.
//
// Parameters:
//   - x: the angle in radians.
//   - turns: the number of quarter turns to add.
func tableSine(x float64, turns int) (result float64, ok bool) {
	n := math.RoundToEven(x / halfPi[0])
	r, ok := reduceSmall(x, n)
	if !ok {
		return 0, false
	}
	turns += int(int64(n) & 3)
	if r.high < 0 { // sin(-r) = -sin(r), and cos(-r) = cos(r).
		r = r.neg()
		if turns&1 == 0 {
			turns += 2
		}
	}

	// This is the sum of the angle of the point and a small angle. The large terms of the result are exact.
	index := int(float64(r.high*sineSteps) + 0.5)
	small := (r.high - float64(float64(index)*(1./sineSteps))) + r.low
	square := float64(small * small)
	sine := float64(square * small * (-1./6 + float64(square*(1./120))))                   // sin(small) - small
	cosine := float64(square * (-1./2 + float64(square*(1./24-float64(square*(1./720)))))) // cos(small) - 1
	point := &sineTable[index]
	var large double
	var main, rest float64
	switch {
	case turns&1 != 0:
		large, main = point.cos, -float64(point.sin.high*small)
		rest = float64(point.cos.high*cosine) - float64(point.sin.high*sine)
	case index > 0:
		large, main = point.sin, float64(point.cos.high*small)
		rest = float64(point.sin.high*cosine) + float64(point.cos.high*sine)
	default:
		// The result is near the angle, thus the angle is the large term.
		large, main = r, float64(square*r.high*(-1./6+float64(square*(1./120-float64(square*(1./5040))))))
	}
	change := main + (rest + large.low)
	result = large.high + change
	low := change - (result - large.high)
	limit := float64(math.Abs(main)*0x1.8p-51) + float64(large.high*0x1p-68)
	ok = result+(low+limit) == result && result+(low-limit) == result
	if turns&2 != 0 {
		result = -result
	}
	return result, ok
}
