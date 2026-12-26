// The curves of equalizers.
// Copyright (c) 2016 Muhammad Faiz <mfcc64@gmail.com>
// Copyright (c) 2020 Paul B Mahol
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

// Ported to Go from libavfilter/af_firequalizer.c and libavfilter/asrc_afirsrc.c in FFmpeg 9.1.

// Package gaincurve calculates the values between the points of a curve, such as the gains of an equalizer.
package gaincurve

import "math"

// Curve is a list of points.
type Curve[F float32 | float64] struct {
	Positions []F // They are in increasing order.
	Values    []F // There is one value for each position.
}

// Line returns a value on the line between two points.
//
// Parameters:
//   - x: the position.
//   - i: the index of the point before the position. It must not be the last point.
func (c *Curve[F]) Line(x F, i int) F {
	before, after := x-c.Positions[i], c.Positions[i+1]-x
	switch {
	case before == 0:
		return c.Values[i]
	case after == 0:
		return c.Values[i+1]
	}
	return (F(before*c.Values[i+1]) + F(after*c.Values[i])) / (c.Positions[i+1] - c.Positions[i])
}

// Cubic returns a value on the curve of the order 3 between two points.
//
// Parameters: refer to [Curve.Line].
func (c *Curve[F]) Cubic(x F, i int) F {
	if x <= c.Positions[i] {
		return c.Values[i]
	}
	unit, value, next := c.Positions[i+1]-c.Positions[i], c.Values[i], c.Values[i+1]
	change := next - value
	first, last := meanSlope(c.slope(i-1, unit), change), meanSlope(change, c.slope(i+1, unit))
	b := F(3*next) - last - F(2*first) - F(3*value)
	a := next - b - first - value
	x = (x - c.Positions[i]) / unit
	return F(a*F(F(x*x)*x)) + F(b*F(x*x)) + F(first*x) + value
}

// slope returns the slope between two points. Outside the curve, it is zero.
//
// Parameters:
//   - i: the index of the first point.
//   - unit: the length for the slope.
func (c *Curve[F]) slope(i int, unit F) F {
	if i < 0 || i+1 >= len(c.Positions) {
		return 0
	}
	return unit * (c.Values[i+1] - c.Values[i]) / (c.Positions[i+1] - c.Positions[i])
}

// meanSlope returns the slope at the point between two segments. The smaller slope has the larger weight.
//
// Parameters:
//   - a, b: the slopes of the segments.
func meanSlope[F float32 | float64](a, b F) F {
	x, y := F(math.Abs(float64(a))), F(math.Abs(float64(b)))
	if sum := x + y; sum > 0 {
		return (F(x*b) + F(y*a)) / sum
	}
	return 0
}
