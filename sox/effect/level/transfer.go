// libSoX Compander Transfer Function
// Copyright (c) 2007 robs@users.sourceforge.net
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

// Ported to Go from src/compandt.c and src/compandt.h in sox_ng 14.9.0.1.

package level

import (
	"errors"
	"math"
	"strings"

	"github.com/avsuite-go/ffmpeg/internal/libm"
	"github.com/avsuite-go/ffmpeg/sox/effect"
)

// segment is a part of a transfer function. It is a line or a parabola that starts at a point.
type segment struct{ x, y, a, b float64 }

// transfer gives the gain for each level. The segments use natural logarithms of the level and of the gain.
type transfer struct {
	segments       []segment // The last one is only the end of the function.
	lowIn, lowGain float64   // Below the level lowIn, the gain is constant.
}

// decibel is the natural logarithm of 1 dB.
const decibel = math.Ln10 / 20

// parseTransfer reads a transfer function.
//
// Parameters:
//   - text: pairs of an input level and an output level in dB, with a comma between all numbers. The first output level is
//     optional. Before the pairs, there can be the size of the round corners in dB with a colon after it.
//   - gain: the gain in dB that the function adds.
func parseTransfer(text string, gain float64) (*transfer, error) {
	knee := .01
	if before, after, ok := strings.Cut(text, ":"); ok {
		value, err := effect.ParseNumber("size of the corners", before)
		if err != nil {
			return nil, err
		}
		knee, text = max(knee, value), after
	}
	points, err := parsePoints(text)
	if err != nil {
		return nil, err
	}

	// The function starts with a line of constant gain.
	points = append([]point{{points[0].x - 2*knee, points[0].y}}, points...)
	for i := 2; i < len(points); {
		before, middle, after := points[i-2], points[i-1], points[i]
		if float64((middle.y-before.y)*(after.x-middle.x)) == float64((after.y-middle.y)*(middle.x-before.x)) {
			points = append(points[:i-1], points[i:]...) // The three points are on one line.
		} else {
			i++
		}
	}
	for i := range points {
		points[i] = point{points[i].x * decibel, (points[i].y + gain) * decibel}
	}
	t := &transfer{segments: roundCorners(points, knee*math.Ln10/20)}
	t.lowIn, t.lowGain = libm.Exp(t.segments[0].x), libm.Exp(t.segments[0].y)
	return t, nil
}

// point is a corner of a transfer function: an input level and its gain.
type point struct{ x, y float64 }

// parsePoints reads the corners of a transfer function in dB. The last corner always has an input level of 0 dB.
//
// Parameters:
//   - text: the numbers.
func parsePoints(text string) ([]point, error) {
	var values []float64
	for _, field := range strings.FieldsFunc(text, func(r rune) bool { return r == ',' }) {
		value := -20 * math.Log10(effect.Scale)
		if field != "-inf" {
			var err error
			if value, err = effect.ParseNumber("level", field); err != nil {
				return nil, err
			}
		}
		if value > 0 {
			return nil, errors.New("the levels of a transfer function must not be more than 0 dB")
		}
		values = append(values, value)
	}
	if len(values) == 0 {
		return nil, errors.New("the transfer function has no levels")
	}
	var points []point
	if len(values)%2 == 1 {
		points, values = append(points, point{x: values[0]}), values[1:]
	}
	for i := 0; i < len(values); i += 2 {
		points = append(points, point{values[i], values[i+1] - values[i]})
	}
	for i := 1; i < len(points); i++ {
		if points[i-1].x >= points[i].x {
			return nil, errors.New("each input level of a transfer function must be more than the one before it")
		}
	}
	if points[len(points)-1].x != 0 {
		points = append(points, point{})
	}
	return points, nil
}

// roundCorners connects points with lines, and puts a parabola at each corner.
//
// Parameters:
//   - points: the corners.
//   - radius: the distance from a corner to the start of its parabola.
func roundCorners(points []point, radius float64) []segment {
	last := len(points) - 1
	var segments []segment
	start := points[0]
	for i := 1; i < last; i++ {
		corner, next := points[i], points[i+1]
		slope := (corner.y - start.y) / (corner.x - start.x)
		theta := math.Atan2(corner.y-start.y, corner.x-start.x)
		r := min(radius, distance(start, corner))
		from := point{corner.x - float64(r*libm.Cos(theta)), corner.y - float64(r*libm.Sin(theta))}
		if i > 1 { // The gain is constant below the first corner.
			segments = append(segments, segment{start.x, start.y, 0, slope})
		}

		theta = math.Atan2(next.y-corner.y, next.x-corner.x)
		r = min(radius, distance(corner, next)/2)
		to := point{corner.x + float64(r*libm.Cos(theta)), corner.y + float64(r*libm.Sin(theta))}

		// The parabola goes through the center of the triangle.
		in1, out1 := (from.x+corner.x+to.x)/3-from.x, (from.y+corner.y+to.y)/3-from.y
		in2, out2 := to.x-from.x, to.y-from.y
		a := (out2/in2 - out1/in1) / (in2 - in1)
		segments = append(segments, segment{from.x, from.y, a, out1/in1 - float64(a*in1)})
		start = to
	}
	end := points[last]
	if last > 1 {
		// SoX calculates this slope before it moves the start of the line to the end of the parabola.
		corner := points[last-1]
		segments = append(segments, segment{start.x, start.y, 0, (end.y - corner.y) / (end.x - corner.x)})
	}
	return append(segments, segment{0, end.y, 0, 0})
}

// distance returns the distance between two points.
//
// Parameters:
//   - p, q: the points.
func distance(p, q point) float64 {
	x, y := q.x-p.x, q.y-p.y
	return math.Sqrt(float64(x*x) + float64(y*y))
}

// gain returns the factor for a level. 1 is the full level.
//
// Parameters:
//   - level: the level.
func (t *transfer) gain(level float64) float64 {
	if level <= t.lowIn {
		return t.lowGain
	}
	in := math.Log(level)
	i := 0
	for i+1 < len(t.segments) && in > t.segments[i+1].x {
		i++
	}
	s := &t.segments[i]
	in -= s.x
	return libm.FastExp(s.y + float64(in*(float64(s.a*in)+s.b)))
}
